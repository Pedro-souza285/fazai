# Offline tests for inside.ps1, under Windows PowerShell 5.1 (as in the Sandbox) or pwsh. The
# identity lookup and the test binaries are replaced by mocks, so no process starts and nothing is
# injected; one case reads this machine's real identity, which must not pass as the Sandbox's.
# The live-input variables are restored exactly after every case, and refusal cases check them
# unchanged whether they started unset or preset. The temp folder (ours, uniquely named) is
# removed at the end; a cleanup failure fails the run. Exits 1 when any case fails.
#
#   powershell -NoProfile -File scripts/windows-sandbox/inside.test.ps1
Set-StrictMode -Version 2.0
$ErrorActionPreference = 'Stop'

$failures = 0
$caseNo = 0
$tmp = Join-Path ([IO.Path]::GetTempPath()) ("fazai inside test $([char]0xE7)$([char]0xE3)o 'q' " + [guid]::NewGuid().ToString('N'))
$liveVars = 'FAZAI_LIVE_WIN32', 'FAZAI_LIVE_WIN32_INPUT'
$savedLive = @{}
foreach ($v in $liveVars) { $savedLive[$v] = [Environment]::GetEnvironmentVariable($v) }

function Assert-True([bool]$Cond, [string]$Message) {
    if (-not $Cond) { throw $Message }
}

# Sets the variables exactly to $Values: a missing or $null entry means unset.
function Set-Live([hashtable]$Values) {
    foreach ($v in $liveVars) {
        if ($null -eq $Values[$v]) {
            if (Test-Path -LiteralPath "Env:\$v") { Remove-Item -LiteralPath "Env:\$v" }
        }
        else { Set-Item -LiteralPath "Env:\$v" -Value $Values[$v] }
    }
}

function Restore-Live { Set-Live $savedLive }

# The two starting points every refusal is checked from: unset, and preset to other values.
$presets = @(@{}, @{ FAZAI_LIVE_WIN32 = '0'; FAZAI_LIVE_WIN32_INPUT = 'preset' })

. (Join-Path $PSScriptRoot 'inside.ps1')
$SettleSeconds = 0
$realIdentity = ${function:Get-SandboxIdentity}

$m = @{}
function Reset-Mock {
    $m.Clear()
    $m.Calls = New-Object System.Collections.ArrayList
    $m.IdentityCalls = 0
    $m.Code = 0
    $m.Throw = $false
    $m.Identity = New-Object psobject -Property ([ordered]@{
            Sid = 'S-1-5-21-11-22-33-504'; Domain = 'SANDBOX'; Name = 'WDAGUtilityAccount'; Machine = 'SANDBOX'
        })
    $m.Plan = '{"nonce":"0123456789abcdef0123456789abcdef","packages":[{"name":"a","run":"^TestA$"},{"name":"b2","run":"^(TestB|TestC_x)$","exe":"C:\\evil.exe"}]}'
}

function Get-SandboxIdentity {
    $m.IdentityCalls++
    $m.Identity
}

function Invoke-TestBinary([string]$FilePath, [string[]]$Arguments, [string]$Stdout, [string]$Stderr, [string]$Work, [int]$TimeoutSeconds) {
    $null = $m.Calls.Add((New-Object psobject -Property @{
                File = $FilePath; Args = ($Arguments -join ' '); Stdout = $Stdout; Stderr = $Stderr; Work = $Work; Timeout = $TimeoutSeconds
                Live = $env:FAZAI_LIVE_WIN32; Input = $env:FAZAI_LIVE_WIN32_INPUT
            }))
    if ($m.Throw) { throw 'cannot start' }
    $m.Code
}

# Runs Invoke-Inside in fresh folders and returns the parsed done.json.
function Invoke-Case {
    $script:caseNo++
    $root = Join-Path $tmp "case $caseNo"
    $m.Bin = Join-Path $root 'bin'
    $m.Results = Join-Path $root 'results'
    $m.Work = Join-Path $root 'work'
    $null = New-Item -ItemType Directory -Path $m.Bin
    $null = New-Item -ItemType Directory -Path $m.Results
    if ($null -ne $m.Plan) { [IO.File]::WriteAllText((Join-Path $m.Bin 'run.json'), $m.Plan) }
    Invoke-Inside -Bin $m.Bin -Results $m.Results -Work $m.Work
    Assert-True (-not (Test-Path -LiteralPath (Join-Path $m.Results 'done.json.tmp'))) 'done.json.tmp left behind'
    [IO.File]::ReadAllText((Join-Path $m.Results 'done.json')) | ConvertFrom-Json
}

function Test-Case([string]$Name, [scriptblock]$Body, [hashtable]$Preset = @{}) {
    Reset-Mock
    $m.Preset = $Preset
    try {
        Set-Live $Preset
        & $Body
        Write-Host "ok   $Name"
    }
    catch {
        $script:failures++
        Write-Host "FAIL $Name`n     $_"
    }
    finally { Restore-Live }
}

# Nothing ran and the live-input variables are exactly as the case preset them.
function Assert-NothingRan($Done, [string]$Status) {
    Assert-True ($Done.status -ceq $Status) "status $($Done.status): $($Done.reason)"
    Assert-True ($m.Calls.Count -eq 0) 'a test binary ran'
    Assert-True (@($Done.packages).Count -eq 0) 'packages reported'
    foreach ($v in $liveVars) {
        $now = [Environment]::GetEnvironmentVariable($v)
        Assert-True ($now -ceq $m.Preset[$v]) "$v is '$now', want '$($m.Preset[$v])'"
    }
}

$null = New-Item -ItemType Directory -Path $tmp
try {
    Test-Case 'the Sandbox account runs each binary with the opt-in and literal arguments' {
        $d = Invoke-Case
        Assert-True ($d.status -ceq 'ok' -and $d.nonce -ceq '0123456789abcdef0123456789abcdef') "done: $($d.status) $($d.reason)"
        Assert-True ($d.identity.Name -ceq 'WDAGUtilityAccount') 'identity not reported'
        Assert-True ($m.Calls.Count -eq 2) "calls: $($m.Calls.Count)"
        $want = @(
            @{ Name = 'a'; Run = '^TestA$' }
            @{ Name = 'b2'; Run = '^(TestB|TestC_x)$' }
        )
        for ($i = 0; $i -lt 2; $i++) {
            $c = $m.Calls[$i]
            $n = $want[$i].Name
            Assert-True ($c.File -ceq (Join-Path $m.Bin "$n.test.exe")) "binary $($c.File)"
            Assert-True ($c.Args -ceq "-test.v -test.count=1 -test.timeout=4m -test.run=$($want[$i].Run)") "args $($c.Args)"
            Assert-True ($c.Stdout -ceq (Join-Path $m.Results "$n.log") -and $c.Stderr -ceq (Join-Path $m.Results "$n.err")) 'log paths'
            Assert-True ($c.Work -ceq $m.Work -and $c.Timeout -eq 300) "work $($c.Work) timeout $($c.Timeout)"
            Assert-True ($c.Live -ceq '1' -and $c.Input -ceq '1') 'opt-in not set for the binary'
            $p = @($d.packages)[$i]
            Assert-True ($p.name -ceq $n -and $p.exit -eq 0 -and $p.timedOut -eq $false) "package $i"
        }
    }

    Test-Case 'a timed-out binary is reported, not hidden' {
        $m.Code = $null
        $d = Invoke-Case
        $p = @($d.packages)[0]
        Assert-True ($d.status -ceq 'ok' -and $null -eq $p.exit -and $p.timedOut -eq $true) "package: $($p.exit) $($p.timedOut)"
    }

    Test-Case 'a failing binary start is an error' {
        $m.Throw = $true
        $d = Invoke-Case
        Assert-True ($d.status -ceq 'error' -and $d.reason -match 'cannot start') "done: $($d.status) $($d.reason)"
    }

    foreach ($bad in @(
            @{ Name = 'RID 500'; Sid = 'S-1-5-21-11-22-33-500' }
            @{ Name = 'too few sub-authorities'; Sid = 'S-1-5-21-11-22-504' }
            @{ Name = 'a well-known SID'; Sid = 'S-1-5-18' }
            @{ Name = 'another name'; Account = 'WDAGUtilityAccountX' }
            @{ Name = 'a domain account'; Domain = 'CORP' }
            @{ Name = 'no machine name'; Domain = ''; Machine = '' }
            @{ Name = 'a trailing newline in the SID'; Sid = "S-1-5-21-11-22-33-504`n" }
            @{ Name = 'an array SID'; Sid = @('S-1-5-21-11-22-33-504') }
            @{ Name = 'an array name'; Account = @('WDAGUtilityAccount') }
            @{ Name = 'an array machine'; Domain = @('SANDBOX'); Machine = @('SANDBOX') }
        )) {
        foreach ($preset in $presets) {
            Test-Case "identity with $($bad.Name) is refused before input is enabled (preset $($preset.Count))" {
                foreach ($k in 'Sid', 'Domain', 'Machine') { if ($bad.ContainsKey($k)) { $m.Identity.$k = $bad[$k] } }
                if ($bad.ContainsKey('Account')) { $m.Identity.Name = $bad.Account }
                Assert-NothingRan (Invoke-Case) 'refused'
            } $preset
        }
    }

    foreach ($bad in @(
            @{ Name = 'missing run.json'; Plan = $null }
            @{ Name = 'malformed run.json'; Plan = '{"nonce":' }
            @{ Name = 'a short nonce'; Plan = '{"nonce":"abc","packages":[{"name":"a","run":"^TestA$"}]}' }
            @{ Name = 'an uppercase nonce'; Plan = '{"nonce":"0123456789ABCDEF0123456789ABCDEF","packages":[{"name":"a","run":"^TestA$"}]}' }
            @{ Name = 'no packages'; Plan = '{"nonce":"0123456789abcdef0123456789abcdef","packages":[]}' }
            @{ Name = 'a path in a name'; Plan = '{"nonce":"0123456789abcdef0123456789abcdef","packages":[{"name":"..\\a","run":"^TestA$"}]}' }
            @{ Name = 'a space in a name'; Plan = '{"nonce":"0123456789abcdef0123456789abcdef","packages":[{"name":"a b","run":"^TestA$"}]}' }
            @{ Name = 'an extra argument in a pattern'; Plan = '{"nonce":"0123456789abcdef0123456789abcdef","packages":[{"name":"a","run":"^TestA$ -test.v"}]}' }
            @{ Name = 'a quote in a pattern'; Plan = '{"nonce":"0123456789abcdef0123456789abcdef","packages":[{"name":"a","run":"^TestA\"$"}]}' }
            @{ Name = 'a wildcard pattern'; Plan = '{"nonce":"0123456789abcdef0123456789abcdef","packages":[{"name":"a","run":".*"}]}' }
            @{ Name = 'an unanchored pattern'; Plan = '{"nonce":"0123456789abcdef0123456789abcdef","packages":[{"name":"a","run":"TestA"}]}' }
            @{ Name = 'a trailing newline in a pattern'; Plan = '{"nonce":"0123456789abcdef0123456789abcdef","packages":[{"name":"a","run":"^TestA$\n"}]}' }
            # One-element arrays: a [string] cast would quietly turn them into their element.
            @{ Name = 'an array nonce'; Plan = '{"nonce":["0123456789abcdef0123456789abcdef"],"packages":[{"name":"a","run":"^TestA$"}]}' }
            @{ Name = 'an array name'; Plan = '{"nonce":"0123456789abcdef0123456789abcdef","packages":[{"name":["a"],"run":"^TestA$"}]}' }
            @{ Name = 'an array pattern'; Plan = '{"nonce":"0123456789abcdef0123456789abcdef","packages":[{"name":"a","run":["^TestA$"]}]}' }
            @{ Name = 'an object package list'; Plan = '{"nonce":"0123456789abcdef0123456789abcdef","packages":{"name":"a","run":"^TestA$"}}' }
            @{ Name = 'a string package'; Plan = '{"nonce":"0123456789abcdef0123456789abcdef","packages":["a"]}' }
            @{ Name = 'a top-level array'; Plan = '[{"nonce":"0123456789abcdef0123456789abcdef","packages":[{"name":"a","run":"^TestA$"}]}]' }
        )) {
        foreach ($preset in $presets) {
            Test-Case "$($bad.Name) runs nothing (preset $($preset.Count))" {
                $m.Plan = $bad.Plan
                $d = Invoke-Case
                Assert-NothingRan $d 'error'
                Assert-True ($m.IdentityCalls -eq 0) 'the plan was not validated before the identity check'
            } $preset
        }
    }

    Test-Case "this machine's real identity is not the Sandbox's" {
        $id = & $realIdentity
        Assert-True ($id.Sid -cmatch '^S-1-5-') "sid $($id.Sid)"
        if ($id.Name -ne 'WDAGUtilityAccount') {
            Assert-True (-not (Test-SandboxIdentity $id)) 'an ordinary account passed as the Sandbox'
        }
    }
}
finally {
    try { Restore-Live }
    catch {
        $failures++
        Write-Host "FAIL cleanup: restore the live-input variables: $_"
    }
    # Our own uniquely named folder; these tests make no links in it.
    try { Remove-Item -LiteralPath $tmp -Recurse -Force }
    catch {
        $failures++
        Write-Host "FAIL cleanup: remove ${tmp}: $_"
    }
}

$global:LASTEXITCODE = 0
if ($failures -gt 0) { Write-Host "$failures failed"; exit 1 }
Write-Host 'all passed'
exit 0
