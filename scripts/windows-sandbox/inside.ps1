# Runs inside Windows Sandbox at logon under Windows PowerShell 5.1 (run.ps1 maps it read-only).
# It checks that it runs as Windows Sandbox's account before it enables live input, runs each test
# binary named in run.json with a deadline, and writes done.json last, carrying run.json's nonce so
# the host can tell this run's results from stale ones. Nothing here is taken from the guest's
# screen or files as code: names and patterns are validated and passed as literal arguments.
param(
    [string]$Bin = 'C:\fazai\bin',
    [string]$Results = 'C:\fazai\results'
)
Set-StrictMode -Version 2.0
$ErrorActionPreference = 'Stop'

$SettleSeconds = 5        # lets the shell settle so test windows can take the foreground
$BinarySeconds = 300      # the binaries' own -test.timeout is 4m
$KillSeconds = 30

function Get-SandboxIdentity {
    $user = [Security.Principal.WindowsIdentity]::GetCurrent().User
    $account = $user.Translate([Security.Principal.NTAccount]).Value
    $parts = $account -split '\\', 2
    New-Object psobject -Property ([ordered]@{
            Sid = $user.Value; Domain = $parts[0]; Name = $parts[-1]; Machine = [Environment]::MachineName
        })
}

# Windows Sandbox's only account is the local WDAGUtilityAccount with RID 504. A same-named
# account elsewhere has another RID or another domain. Every part must be one string: an array
# would turn -match and -eq into filters.
function Test-SandboxIdentity($Identity) {
    foreach ($k in 'Sid', 'Name', 'Domain', 'Machine') { if ($Identity.$k -isnot [string]) { return $false } }
    [bool]($Identity.Sid -cmatch '^S-1-5-21-\d+-\d+-\d+-504\z' -and $Identity.Name -eq 'WDAGUtilityAccount' -and
        $Identity.Machine -and $Identity.Domain -eq $Identity.Machine)
}

# Ends a process this script started, through its object, within KillSeconds, and releases it.
# Failures are added to $Errors, never dropped.
function Stop-Owned($Process, [string]$What, $Errors) {
    try {
        if (-not $Process.HasExited) {
            try { $Process.Kill() } catch [InvalidOperationException] { } # exited meanwhile: checked below
            if (-not $Process.WaitForExit($KillSeconds * 1000)) { $null = $Errors.Add("$What ($($Process.Id)) did not exit after kill") }
        }
    }
    catch { $null = $Errors.Add("stop $($What): $_") }
    finally { $Process.Dispose() }
}

# Starts one binary with literal arguments (validated: no spaces or quotes, so Start-Process's
# joining keeps them intact) and returns its exit code, or $null when it passed the deadline and its
# process tree was ended by taskkill on its PID. Whatever happens, the processes it started are
# gone and released before it returns, and any failure on the way is thrown, not dropped.
function Invoke-TestBinary([string]$FilePath, [string[]]$Arguments, [string]$Stdout, [string]$Stderr, [string]$Work, [int]$TimeoutSeconds) {
    $p = Start-Process -FilePath $FilePath -ArgumentList $Arguments -WorkingDirectory $Work -NoNewWindow -PassThru `
        -RedirectStandardOutput $Stdout -RedirectStandardError $Stderr
    $errors = New-Object System.Collections.ArrayList
    $code = $null
    try {
        $null = $p.Handle # Windows PowerShell loses ExitCode unless the handle is opened before exit
        if ($p.WaitForExit($TimeoutSeconds * 1000)) {
            $code = $p.ExitCode
        }
        else {
            # The binary's helpers are its children: end the tree from the process we hold.
            $k = Start-Process -FilePath (Join-Path $env:SystemRoot 'System32\taskkill.exe') -ArgumentList @('/PID', "$($p.Id)", '/T', '/F') -NoNewWindow -PassThru
            try {
                $null = $k.Handle
                if (-not $k.WaitForExit($KillSeconds * 1000)) { $null = $errors.Add("taskkill did not finish within $KillSeconds seconds") }
                elseif ($k.ExitCode -ne 0) { $null = $errors.Add("taskkill exited with $($k.ExitCode)") }
            }
            finally { Stop-Owned $k 'taskkill' $errors }
            if (-not $p.WaitForExit($KillSeconds * 1000)) { $null = $errors.Add("$FilePath outlived taskkill") }
        }
    }
    catch { $null = $errors.Add("$_") }
    finally { Stop-Owned $p $FilePath $errors }
    if ($errors.Count -gt 0) { throw ($errors -join '; ') }
    $code
}

function Invoke-Inside([string]$Bin, [string]$Results, [string]$Work) {
    $packages = New-Object System.Collections.ArrayList
    $done = [ordered]@{ nonce = ''; status = 'error'; reason = ''; identity = $null; packages = $packages }
    try {
        # Types are checked, never coerced: [string] of a one-element array would pass its element.
        $text = [IO.File]::ReadAllText((Join-Path $Bin 'run.json'))
        # An object at the top: pwsh would unwrap a one-element array that 5.1 keeps whole.
        if (-not $text.TrimStart().StartsWith('{')) { throw 'run.json is not an object' }
        $plan = $text | ConvertFrom-Json
        if ($plan -isnot [Management.Automation.PSCustomObject]) { throw 'run.json is not an object' }
        $nonce = $plan.nonce
        if ($nonce -isnot [string] -or $nonce -cnotmatch '^[0-9a-f]{32}\z') { throw 'run.json has no valid nonce' }
        $done.nonce = $nonce
        $list = $plan.packages
        if ($list -isnot [object[]] -or $list.Count -lt 1 -or $list.Count -gt 16) { throw 'run.json has no valid package list' }
        foreach ($p in $list) {
            if ($p -isnot [Management.Automation.PSCustomObject]) { throw 'run.json has an invalid package' }
            if ($p.name -isnot [string] -or $p.name -cnotmatch '^[a-z0-9]{1,32}\z') { throw 'run.json has an invalid package name' }
            if ($p.run -isnot [string] -or $p.run -cnotmatch '^\^(Test[A-Za-z0-9_]{1,64}|\(Test[A-Za-z0-9_]{1,64}(\|Test[A-Za-z0-9_]{1,64}){0,15}\))\$\z') {
                throw "run.json has an invalid test pattern for $($p.name)"
            }
        }
        $identity = Get-SandboxIdentity
        $done.identity = $identity
        if (-not (Test-SandboxIdentity $identity)) {
            $done.status = 'refused'
            $done.reason = "running as $($identity.Domain)\$($identity.Name), not Windows Sandbox's account"
            return
        }
        # Only now, inside the Sandbox, for this process and the tests it starts.
        $env:FAZAI_LIVE_WIN32 = '1'
        $env:FAZAI_LIVE_WIN32_INPUT = '1'
        Start-Sleep -Seconds $SettleSeconds
        $null = New-Item -ItemType Directory -Force -Path $Work
        foreach ($p in $list) {
            $code = Invoke-TestBinary -FilePath (Join-Path $Bin "$($p.name).test.exe") `
                -Arguments @('-test.v', '-test.count=1', '-test.timeout=4m', "-test.run=$($p.run)") `
                -Stdout (Join-Path $Results "$($p.name).log") -Stderr (Join-Path $Results "$($p.name).err") `
                -Work $Work -TimeoutSeconds $BinarySeconds
            $null = $packages.Add([ordered]@{ name = $p.name; exit = $code; timedOut = ($null -eq $code) })
        }
        $done.status = 'ok'
    }
    catch {
        $done.status = 'error'
        $done.reason = "$_"
    }
    finally {
        $tmp = Join-Path $Results 'done.json.tmp'
        [IO.File]::WriteAllText($tmp, (New-Object psobject -Property $done | ConvertTo-Json -Depth 4))
        Move-Item -LiteralPath $tmp -Destination (Join-Path $Results 'done.json') -Force
    }
}

# Dot-sourced by inside.test.ps1 for its functions only.
if ($MyInvocation.InvocationName -eq '.') { return }
Invoke-Inside -Bin $Bin -Results $Results -Work (Join-Path $env:TEMP 'fazai-tests')
