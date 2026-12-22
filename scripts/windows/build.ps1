#!/usr/bin/env pwsh
#Requires -Version 7.0
# Builds the Windows release binary: pure Go (GOOS=windows, CGO_ENABLED=0), -trimpath so no local
# file path (C:\Users\<name>\...) is written into it, and -s -w to drop the symbol and DWARF tables.
# Needs PowerShell 7 or later (pwsh), not Windows PowerShell 5.1.
#
# internal/winres first writes the icon, version and manifest into cmd/fazai as a .syso object that
# go build links in. It is removed again, so a later plain go build can't pick up an old version.
#
#   pwsh scripts/windows/build.ps1                                # <checkout>\bin\fazai.exe
#   pwsh scripts/windows/build.ps1 -Out out\fazai.exe -Check      # relative to your location
#
# -Check also fails when the checkout or the module cache path is still embedded, whatever its
# case or slashes. The caller's location, GOOS and CGO_ENABLED are restored on every path,
# failures included.
#
# From PR #3 (5273379).
[CmdletBinding()]
param(
    [string]$Out,
    [switch]$Check
)
Set-StrictMode -Version 3.0
$ErrorActionPreference = 'Stop'

# The version ends up inside the -ldflags argument, so anything beyond a plain describe string
# (spaces, quotes, '=') could smuggle extra linker flags in.
$versionPattern = '^[0-9A-Za-z][0-9A-Za-z._+-]{0,127}\z'

# The variables this script sets for go, restored afterwards exactly as the caller had them.
$buildEnv = [ordered]@{ GOOS = 'windows'; CGO_ENABLED = '0' }

# Puts back a value saved with GetEnvironmentVariable ($null when it was absent). Not
# [Environment]::SetEnvironmentVariable: pwsh binds a $null argument to "", which leaves the
# variable set but empty instead of removing it. $Value is untyped for the same reason.
function Restore-EnvValue([string]$Name, $Value) {
    if ($null -eq $Value) {
        if (Test-Path -LiteralPath "Env:$Name") { Remove-Item -LiteralPath "Env:$Name" }
    }
    else {
        Set-Item -LiteralPath "Env:$Name" -Value $Value
    }
}

function Resolve-OutPath([string]$Root, [bool]$Given) {
    $path = Join-Path $Root 'bin\fazai.exe'
    if ($Given) {
        if ([string]::IsNullOrWhiteSpace($Out)) { throw '-Out must name a file' }
        $path = $Out
    }
    $provider = $null
    $drive = $null
    # Relative to the caller's location (not the checkout), like any other command's path argument.
    $full = $ExecutionContext.SessionState.Path.GetUnresolvedProviderPathFromPSPath($path, [ref]$provider, [ref]$drive)
    if ($provider.Name -ne 'FileSystem') { throw "-Out must be a file system path: $path" }
    if ([IO.Path]::GetExtension($full) -ne '.exe') { throw "-Out must end in .exe: $path" }
    if (Test-Path -LiteralPath $full -PathType Container) { throw "-Out is a directory: $full" }
    return $full
}

function Get-BuildVersion {
    $lines = $null
    $code = 0
    try {
        $lines = @(& git describe --tags --always --dirty 2>$null)
        $code = $LASTEXITCODE
    }
    catch [System.Management.Automation.CommandNotFoundException] {
        $code = -1
    }
    if ($code -ne 0 -or $lines.Count -eq 0) {
        # Same fallback as the Makefile: a tarball or a shallow clone without git still builds.
        Write-Warning "git describe failed (exit $code), building version dev"
        return 'dev'
    }
    if ($lines.Count -ne 1) { throw "git describe printed $($lines.Count) lines, expected one" }
    $version = "$($lines[0])".Trim()
    if ($version -cnotmatch $versionPattern) { throw "git describe printed an unexpected version: $version" }
    return $version
}

# Returns the first of Paths embedded in Bytes, or $null. Go stores paths as UTF-8; both sides use
# / as the separator and compare case-insensitively (Windows paths are), non-ASCII letters too.
# Bytes that are not UTF-8 decode to U+FFFD, which no path contains.
function Find-EmbeddedPath([byte[]]$Bytes, [string[]]$Paths) {
    $text = [Text.Encoding]::UTF8.GetString($Bytes).Replace('\', '/')
    foreach ($p in $Paths) {
        $needle = $p.Replace('\', '/').TrimEnd('/')
        # A drive root alone ("C:") would match unrelated text; never silently skip it either.
        if ($needle.Length -lt 4) { throw "path too short to check: $p" }
        if ($text.IndexOf($needle, [StringComparison]::OrdinalIgnoreCase) -ge 0) { return $p }
    }
    return $null
}

$root = (Resolve-Path -LiteralPath (Join-Path $PSScriptRoot '..\..')).ProviderPath
if (-not (Test-Path -LiteralPath (Join-Path $root 'go.mod') -PathType Leaf)) {
    throw "not a fazai checkout (no go.mod): $root"
}
# Resolved before moving to the checkout, so a relative -Out means the caller's location.
$outPath = Resolve-OutPath -Root $root -Given ($PSBoundParameters.ContainsKey('Out'))

$savedEnv = @{}
foreach ($name in $buildEnv.Keys) {
    $savedEnv[$name] = [Environment]::GetEnvironmentVariable($name)
}
# A private stack name: Pop-Location below can only undo our own Push-Location.
Push-Location -LiteralPath $root -StackName fazai-build
try {
    $version = Get-BuildVersion
    $outDir = Split-Path -Parent $outPath
    if (-not (Test-Path -LiteralPath $outDir -PathType Container)) {
        New-Item -ItemType Directory -Path $outDir -Force | Out-Null
    }

    foreach ($name in $buildEnv.Keys) {
        Set-Item -LiteralPath "Env:$name" -Value $buildEnv[$name]
    }
    & go run ./internal/winres -version $version -dir cmd/fazai
    if ($LASTEXITCODE -ne 0) { throw "writing the Windows resources failed (exit $LASTEXITCODE)" }
    & go build -trimpath "-ldflags=-s -w -X main.version=$version" -o $outPath ./cmd/fazai
    if ($LASTEXITCODE -ne 0) { throw "go build failed (exit $LASTEXITCODE)" }
    if (-not (Test-Path -LiteralPath $outPath -PathType Leaf)) { throw "go build wrote no binary: $outPath" }
    $bytes = [IO.File]::ReadAllBytes($outPath)
    # Every Windows executable starts with the DOS header magic; anything else is the wrong target.
    if ($bytes.Length -lt 2 -or $bytes[0] -ne 0x4D -or $bytes[1] -ne 0x5A) {
        throw "go build did not write a Windows executable: $outPath"
    }
    $size = [math]::Round($bytes.Length / 1MB, 1)
    Write-Host "built $outPath ($size MB, version $version)"

    if ($Check) {
        $modcache = @(& go env GOMODCACHE)
        if ($LASTEXITCODE -ne 0) { throw "go env GOMODCACHE failed (exit $LASTEXITCODE)" }
        if ($modcache.Count -ne 1 -or [string]::IsNullOrWhiteSpace($modcache[0])) {
            throw 'go env GOMODCACHE printed no path'
        }
        # The paths that would identify the build machine: this checkout and the module cache.
        $found = Find-EmbeddedPath -Bytes $bytes -Paths @($root, "$($modcache[0])".Trim())
        if ($null -ne $found) { throw "the binary still embeds a local path: $found" }
        Write-Host 'no local paths embedded'
    }
}
finally {
    Remove-Item -Path (Join-Path $root 'cmd\fazai\rsrc_windows_*.syso') -ErrorAction Ignore
    # One the caller never set is removed again; an empty one stays empty.
    foreach ($name in $savedEnv.Keys) {
        Restore-EnvValue $name $savedEnv[$name]
    }
    Pop-Location -StackName fazai-build
}
# Reaching here means success: don't leave an earlier native exit code (a failed git describe)
# for a caller, such as a GitHub pwsh step, that exits with $LASTEXITCODE.
exit 0
