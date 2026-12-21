#!/usr/bin/env pwsh
#Requires -Version 7.0
<#
.SYNOPSIS
  Runs fazai's live Windows input tests inside a fresh Windows Sandbox.

.DESCRIPTION
  Compiles a fixed list of test binaries on the host (no Go inside the sandbox) into a new,
  uniquely named folder under -Out, maps them read-only into Windows Sandbox with networking and
  every redirection disabled, and runs only the named live tests at logon. inside.ps1 checks the
  Sandbox account before it enables input, and every test checks again through
  wintest.RequireLiveInput (Windows Sandbox, or a disposable test VM an admin marked, plus the
  opt-in). The run fails unless every named test passed in this run: missing, skipped, failed,
  stale or malformed results all fail. Only the sandbox this script started is stopped, and only
  its own files are removed; logs stay in the results folder.

.EXAMPLE
  pwsh scripts/windows-sandbox/run.ps1
#>
[CmdletBinding()]
param(
    # An existing folder on a local fixed drive, as an absolute path; the run gets a new child
    # folder in it and never deletes anything else.
    [string]$Out = [IO.Path]::GetTempPath(),
    [ValidateRange(5, 90)][int]$TimeoutMinutes = 30
)
Set-StrictMode -Version 3.0
$ErrorActionPreference = 'Stop'

$SandboxScriptDir = $PSScriptRoot

# The only tests that run. Each injects input or drives the real desktop and is gated in Go by
# wintest.RequireLiveInput or winsys.LiveInputAllowed, so the same binaries skip everywhere else.
$SandboxTests = @(
    @{ Name = 'win32'; Package = './internal/desktop/win32'; Tests = @('TestSandboxInput') }
    @{ Name = 'uia'; Package = './internal/desktop/uia'; Tests = @('TestSandboxActions', 'TestSandboxPasswordNotRead') }
    @{ Name = 'wintest'; Package = './internal/winsys/wintest'; Tests = @('TestSandboxWindow', 'TestOpenRejectsBadText') }
    @{ Name = 'winsys'; Package = './internal/winsys'; Tests = @('TestSandboxClipboardRoundTrip') }
    @{ Name = 'winhud'; Package = './internal/ui/winhud'; Tests = @('TestRunShowsAQuestionWithoutActivationAndCleansUp', 'TestSandboxHUD') }
)

$SandboxLogon = 'powershell.exe -NoProfile -ExecutionPolicy Bypass -File C:\fazai\bin\inside.ps1'
$CompileSeconds = 900
$WsbSeconds = 120
$WsbStartSeconds = 300
$KillSeconds = 10
$MaxDoneBytes = 64KB
$MaxLogBytes = 8MB

# Ends a process this script started, through its object (never by name), within KillSeconds,
# and releases it. Failures are added to $Errors, never dropped.
function Stop-Owned([Diagnostics.Process]$Process, [string]$What, [Collections.Generic.List[string]]$Errors) {
    try {
        if (-not $Process.HasExited) {
            try { $Process.Kill($true) } catch [InvalidOperationException] { } # exited meanwhile: checked below
            if (-not $Process.WaitForExit($KillSeconds * 1000)) { $Errors.Add("$What ($($Process.Id)) did not exit after kill") }
        }
    }
    catch { $Errors.Add("stop $($What): $_") }
    finally { $Process.Dispose() }
}

# Throws the first error together with every cleanup failure; nothing is lost.
function Assert-NoErrors($Primary, [Collections.Generic.List[string]]$Errors) {
    if ($Errors.Count -gt 0) {
        $msg = "cleanup failed: $($Errors -join '; ')"
        if ($Primary) { $msg = "$Primary; $msg" }
        throw $msg
    }
    if ($Primary) { throw $Primary }
}

# Runs a program with literal arguments (no shell, no string building) and a deadline. On the
# deadline, and on any error, it kills the tree of the process it started. Environment changes
# apply to the child only.
function Invoke-Native([string]$FilePath, [string[]]$ArgumentList, [int]$TimeoutSeconds, [hashtable]$Environment = @{}, [string]$WorkingDirectory = '') {
    $psi = [Diagnostics.ProcessStartInfo]::new($FilePath)
    foreach ($a in $ArgumentList) { $psi.ArgumentList.Add($a) }
    foreach ($k in $Environment.Keys) { $psi.Environment[$k] = $Environment[$k] }
    if ($WorkingDirectory) { $psi.WorkingDirectory = $WorkingDirectory }
    $psi.UseShellExecute = $false
    $psi.RedirectStandardInput = $true
    $psi.RedirectStandardOutput = $true
    $psi.RedirectStandardError = $true
    $primary = $null
    $errors = [Collections.Generic.List[string]]::new()
    $result = $null
    $p = [Diagnostics.Process]::Start($psi)
    # catch records the first error; finally ends the process even when the run is interrupted.
    try {
        try {
            $p.StandardInput.Close()
            $stdout = $p.StandardOutput.ReadToEndAsync()
            $stderr = $p.StandardError.ReadToEndAsync()
            if (-not $p.WaitForExit($TimeoutSeconds * 1000)) {
                throw "$FilePath $($ArgumentList[0]) did not finish within $TimeoutSeconds seconds"
            }
            # A grandchild holding the pipes open must not hang the run either.
            if (-not [Threading.Tasks.Task]::WaitAll(@($stdout, $stderr), 30000)) {
                throw "$FilePath $($ArgumentList[0]) kept its output open after exiting"
            }
            $result = [pscustomobject]@{ ExitCode = $p.ExitCode; Output = $stdout.Result; Error = $stderr.Result }
        }
        catch { $primary = "$_" }
    }
    finally { Stop-Owned $p $FilePath $errors }
    Assert-NoErrors $primary $errors
    $result
}

function Invoke-Checked([string]$FilePath, [string[]]$ArgumentList, [int]$TimeoutSeconds, [hashtable]$Environment = @{}, [string]$WorkingDirectory = '') {
    $r = Invoke-Native $FilePath $ArgumentList $TimeoutSeconds $Environment $WorkingDirectory
    if ($r.ExitCode -ne 0) { throw "$FilePath $($ArgumentList[0]) failed (exit $($r.ExitCode)): $(Format-Untrusted "$($r.Error)$($r.Output)" 2000)" }
    $r
}

# Starts a long-lived program (wsb connect returns only when its window closes) and returns the
# process object, which is the only handle used to stop it.
function Start-Held([string]$FilePath, [string[]]$ArgumentList) {
    $psi = [Diagnostics.ProcessStartInfo]::new($FilePath)
    foreach ($a in $ArgumentList) { $psi.ArgumentList.Add($a) }
    $psi.UseShellExecute = $false
    [Diagnostics.Process]::Start($psi)
}

function Stop-Held($Process) {
    $errors = [Collections.Generic.List[string]]::new()
    Stop-Owned $Process 'wsb connect' $errors
    Assert-NoErrors $null $errors
}

function New-Nonce {
    $b = [byte[]]::new(16)
    $rng = [Security.Cryptography.RandomNumberGenerator]::Create()
    try { $rng.GetBytes($b) } finally { $rng.Dispose() }
    -join ($b | ForEach-Object { $_.ToString('x2') })
}

# Run pattern for go test -run: exact names only.
function Get-RunPattern([string[]]$Tests) {
    if ($Tests.Count -eq 1) { return "^$($Tests[0])`$" }
    '^(' + ($Tests -join '|') + ')$'
}

# Text from the guest or a tool, for messages: bounded, with no control, format (bidi, zero-width)
# or unassigned characters that could rewrite the console.
function Format-Untrusted($Value, [int]$Max = 200) {
    $s = "$Value" -replace '[\p{Cc}\p{Cf}\p{Cs}\p{Co}\p{Cn}]', '?'
    if ($s.Length -gt $Max) { $s = $s.Substring(0, $Max) + '…' }
    $s
}

# The caller's folder must be an absolute path on a local fixed drive (no UNC, device, provider or
# drive-relative path, checked before anything touches it), an existing directory, and reached
# through no link or junction, so the run folder lands where the caller meant and nowhere else.
function Resolve-OutFolder([string]$Out) {
    if ($Out -cnotmatch '^[A-Za-z]:\\' -or $Out -match '[/]' -or $Out.Contains('::')) {
        throw "$(Format-Untrusted $Out) is not an absolute path on a local drive"
    }
    if ([IO.DriveInfo]::new($Out.Substring(0, 1)).DriveType -ne [IO.DriveType]::Fixed) {
        throw "$(Format-Untrusted $Out) is not on a local fixed drive"
    }
    $item = Get-Item -LiteralPath $Out -Force -ErrorAction SilentlyContinue
    if ($null -eq $item -or $item.PSProvider.Name -ne 'FileSystem' -or $item -isnot [IO.DirectoryInfo]) {
        throw "$(Format-Untrusted $Out) is not an existing local folder"
    }
    for ($d = $item; $null -ne $d; $d = $d.Parent) {
        if ($d.Attributes -band [IO.FileAttributes]::ReparsePoint) { throw "$(Format-Untrusted $d.FullName) is a link or junction" }
    }
    $item.FullName
}

# The .wsb configuration, built through the DOM so paths are escaped, never spliced into markup.
function New-SandboxConfig([string]$Bin, [string]$Results) {
    $doc = [xml]::new()
    $root = $doc.AppendChild($doc.CreateElement('Configuration'))
    $add = {
        param([Xml.XmlNode]$Parent, [string]$Name, [string]$Text)
        $e = $Parent.AppendChild($doc.CreateElement($Name))
        if ($Text) { $e.InnerText = $Text }
        $e
    }
    foreach ($n in 'Networking', 'vGPU', 'ClipboardRedirection', 'AudioInput', 'VideoInput', 'PrinterRedirection') {
        $null = & $add $root $n 'Disable'
    }
    $maps = & $add $root 'MappedFolders'
    foreach ($mapping in @(@($Bin, 'C:\fazai\bin', 'true'), @($Results, 'C:\fazai\results', 'false'))) {
        $f = & $add $maps 'MappedFolder'
        $null = & $add $f 'HostFolder' $mapping[0]
        $null = & $add $f 'SandboxFolder' $mapping[1]
        $null = & $add $f 'ReadOnly' $mapping[2]
    }
    $logon = & $add $root 'LogonCommand'
    $null = & $add $logon 'Command' $SandboxLogon
    $doc.OuterXml
}

# Parses JSON as one value: -NoEnumerate keeps a top-level array an array, so [{...}] never
# passes for the object inside it. Malformed text yields $null.
function ConvertFrom-JsonValue([string]$Text) {
    try { , (ConvertFrom-Json -InputObject $Text -NoEnumerate) } catch { $null }
}

function Get-SandboxCount {
    $r = Invoke-Checked 'wsb' @('list', '--raw') $WsbSeconds
    $j = ConvertFrom-JsonValue $r.Output
    if ($j -isnot [Management.Automation.PSCustomObject] -or $j.PSObject.Properties.Name -notcontains 'WindowsSandboxEnvironments' -or
        $j.PSObject.Properties['WindowsSandboxEnvironments'].Value -isnot [object[]]) {
        throw "wsb list gave an answer this script doesn't understand"
    }
    $j.PSObject.Properties['WindowsSandboxEnvironments'].Value.Count
}

# Starts the sandbox under the id this run chose, so the run owns it whatever wsb answers.
function Start-Sandbox([string]$Id, [string]$Config) {
    $r = Invoke-Checked 'wsb' @('start', '--id', $Id, '--config', $Config, '--raw') $WsbStartSeconds
    $j = ConvertFrom-JsonValue $r.Output
    $got = $null
    if ($j -is [Management.Automation.PSCustomObject] -and $j.PSObject.Properties.Name -contains 'Id') { $got = $j.PSObject.Properties['Id'].Value }
    $g = [guid]::Empty
    if ($got -isnot [string] -or -not [guid]::TryParse($got, [ref]$g) -or $g -ne [guid]$Id) {
        throw "wsb start did not confirm sandbox $Id"
    }
}

# Reads a file the guest wrote, after the guest stopped: an exact name in the results folder, a
# plain file (no link or junction, so no read lands elsewhere on the host), and bounded in size.
function Read-GuestFile([string]$Dir, [string]$Name, [long]$MaxBytes) {
    $item = Get-Item -LiteralPath (Join-Path $Dir $Name) -Force -ErrorAction SilentlyContinue
    if ($null -eq $item) { throw "the sandbox left no $Name" }
    if ($item -isnot [IO.FileInfo] -or ($item.Attributes -band [IO.FileAttributes]::ReparsePoint)) { throw "$Name is not a plain file" }
    if ($item.Length -gt $MaxBytes) { throw "$Name is larger than $MaxBytes bytes" }
    [IO.File]::ReadAllText($item.FullName)
}

# One field of a parsed JSON object, of exactly one of the given types. The comma keeps an array
# value whole: PowerShell would otherwise enumerate it on output, flattening or dropping it.
function Get-Field($Object, [string]$Name, [string]$What, [type[]]$Types) {
    if ($Object -isnot [Management.Automation.PSCustomObject] -or $Object.PSObject.Properties.Name -notcontains $Name) {
        throw "$What has no $Name"
    }
    $v = $Object.PSObject.Properties[$Name].Value
    $ok = $false
    foreach ($t in $Types) { if ($null -ne $v -and $v.GetType() -eq $t) { $ok = $true } }
    if (-not $ok) { throw "$What has an invalid $Name" }
    , $v
}

# Accepts the run only if the guest finished this run (nonce), as the Sandbox account, ran every
# package in order with exit 0, and every named test passed with nothing skipped or failed.
function Test-SandboxResults([string]$Results, [string]$Nonce) {
    $dir = Get-Item -LiteralPath $Results -Force
    if ($dir.Attributes -band [IO.FileAttributes]::ReparsePoint) { throw "the results folder became a link" }
    $done = ConvertFrom-JsonValue (Read-GuestFile $Results 'done.json' $MaxDoneBytes)
    if ($null -eq $done) { throw "done.json is not valid JSON" }
    if ((Get-Field $done 'nonce' 'done.json' ([string])) -cne $Nonce) { throw "done.json is from another run" }
    $status = Get-Field $done 'status' 'done.json' ([string])
    if ($status -cne 'ok') {
        $reason = if ($done.PSObject.Properties.Name -contains 'reason') { $done.PSObject.Properties['reason'].Value } else { '' }
        throw "the sandbox run ended with '$(Format-Untrusted $status)': $(Format-Untrusted $reason)"
    }
    $identity = Get-Field $done 'identity' 'done.json' ([Management.Automation.PSCustomObject])
    $sid = Get-Field $identity 'Sid' 'identity' ([string])
    $name = Get-Field $identity 'Name' 'identity' ([string])
    $domain = Get-Field $identity 'Domain' 'identity' ([string])
    $machine = Get-Field $identity 'Machine' 'identity' ([string])
    if ($sid -cnotmatch '^S-1-5-21-\d+-\d+-\d+-504\z' -or $name -ne 'WDAGUtilityAccount' -or -not $machine -or $domain -ne $machine) {
        throw "the tests ran as $(Format-Untrusted "$domain\$name"), not Windows Sandbox's account"
    }
    $packages = Get-Field $done 'packages' 'done.json' ([object[]])
    if ($packages.Count -ne $SandboxTests.Count) { throw "done.json lists $($packages.Count) packages, want $($SandboxTests.Count)" }
    for ($i = 0; $i -lt $SandboxTests.Count; $i++) {
        $want = $SandboxTests[$i]
        $got = $packages[$i]
        $gotName = Get-Field $got 'name' "package $i" ([string])
        if ($gotName -cne $want.Name) { throw "package $i is $(Format-Untrusted $gotName), want $($want.Name)" }
        if (Get-Field $got 'timedOut' $want.Name ([bool])) { throw "$($want.Name) timed out" }
        $code = Get-Field $got 'exit' $want.Name ([long], [int])
        if ($code -ne 0) { throw "$($want.Name) exited with $code" }
        $log = Read-GuestFile $Results "$($want.Name).log" $MaxLogBytes
        $err = Read-GuestFile $Results "$($want.Name).err" $MaxLogBytes
        foreach ($t in $want.Tests) {
            if ($log -cnotmatch "(?m)^--- PASS: $([regex]::Escape($t)) \(") { throw "$($want.Name): $t did not pass" }
        }
        if ("$log`n$err" -match '(?m)^\s*--- (SKIP|FAIL)|^panic:|^FAIL|no tests to run') { throw "$($want.Name): a test failed or was skipped" }
        if ($log -cnotmatch '(?:^|\n)PASS\r?\n?\z') { throw "$($want.Name): the test binary did not end with PASS" }
    }
}

function Wait-SandboxDone([string]$Results, [int]$TimeoutSeconds, [int]$PollMilliseconds) {
    $deadline = [DateTime]::UtcNow.AddSeconds($TimeoutSeconds)
    while (-not (Test-Path -LiteralPath (Join-Path $Results 'done.json'))) {
        if ([DateTime]::UtcNow -gt $deadline) { throw "the sandbox did not finish within $TimeoutSeconds seconds; partial logs in $Results" }
        Start-Sleep -Milliseconds $PollMilliseconds
    }
}

function Invoke-SandboxRun([string]$Out, [int]$TimeoutSeconds, [int]$PollMilliseconds = 3000) {
    $parent = Resolve-OutFolder $Out
    $repo = (Resolve-Path -LiteralPath (Join-Path $SandboxScriptDir '..' '..')).ProviderPath
    $run = Join-Path $parent ('fazai-sandbox-' + [guid]::NewGuid().ToString('N'))
    $bin = Join-Path $run 'bin'
    $results = Join-Path $run 'results'
    $owned = [Collections.Generic.List[string]]::new()
    $errors = [Collections.Generic.List[string]]::new()
    $primary = $null
    $id = $null
    $connect = $null
    # No -Force: a name that already exists fails instead of reusing someone's folder.
    foreach ($d in $run, $bin, $results) { $null = New-Item -ItemType Directory -Path $d }
    $nonce = New-Nonce
    # catch records the first error; finally stops what was started and removes what was written,
    # even when the run is interrupted. Every cleanup step is attempted whatever failed before it.
    try {
        try {
            foreach ($t in $SandboxTests) {
                $exe = Join-Path $bin "$($t.Name).test.exe"
                $owned.Add($exe)
                Write-Host "Compiling $($t.Name) tests"
                $null = Invoke-Checked 'go' @('test', '-c', '-o', $exe, $t.Package) $CompileSeconds @{ CGO_ENABLED = '0' } $repo
            }
            $inside = Join-Path $bin 'inside.ps1'
            $owned.Add($inside)
            Copy-Item -LiteralPath (Join-Path $SandboxScriptDir 'inside.ps1') -Destination $inside
            $planFile = Join-Path $bin 'run.json'
            $owned.Add($planFile)
            $plan = @{ nonce = $nonce; packages = @($SandboxTests | ForEach-Object { @{ name = $_.Name; run = Get-RunPattern $_.Tests } }) }
            [IO.File]::WriteAllText($planFile, ($plan | ConvertTo-Json -Depth 4))

            if ((Get-SandboxCount) -gt 0) { throw "Windows Sandbox is already running; only one instance can run at a time. Close it and retry." }
            # Chosen here and owned from now on: even a start that times out or answers oddly is
            # stopped by this id, and no other.
            $id = [guid]::NewGuid().ToString()
            Write-Host "Starting Windows Sandbox $id (results in $results)"
            Start-Sandbox $id (New-SandboxConfig $bin $results)
            # The logon command and input need an interactive session: connecting logs the user on.
            $connect = Start-Held 'wsb' @('connect', '--id', $id)
            Wait-SandboxDone $results $TimeoutSeconds $PollMilliseconds
        }
        catch { $primary = "$_" }
    }
    finally {
        if ($id) { try { $null = Invoke-Checked 'wsb' @('stop', '--id', $id) $WsbSeconds } catch { $errors.Add("stop sandbox ${id}: $_") } }
        if ($connect) { try { Stop-Held $connect } catch { $errors.Add("stop wsb connect: $_") } }
        foreach ($f in $owned) { try { [IO.File]::Delete($f) } catch { $errors.Add("remove $($f): $_") } }
        try { [IO.Directory]::Delete($bin, $false) } catch { $errors.Add("remove $($bin): $_") }
    }
    Assert-NoErrors $primary $errors
    Test-SandboxResults $results $nonce
    foreach ($t in $SandboxTests) { Write-Host ("{0,-8} PASS {1}" -f $t.Name, ($t.Tests -join ', ')) }
    Write-Host "Logs: $results"
}

# Dot-sourced by run.test.ps1 for its functions only.
if ($MyInvocation.InvocationName -eq '.') { return }
try {
    Invoke-SandboxRun -Out $Out -TimeoutSeconds ($TimeoutMinutes * 60)
}
catch {
    Write-Host "FAIL: $(Format-Untrusted $_ 4000)"
    exit 1
}
exit 0
