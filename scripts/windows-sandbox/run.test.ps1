#!/usr/bin/env pwsh
#Requires -Version 7.0
# Offline tests for run.ps1, plus the parser gate for every sandbox script. go and wsb are replaced
# by a mock Invoke-Native that also plays the guest, and wsb connect by a recording mock: nothing
# compiles, no Sandbox starts, no input is injected, no network path is touched. Only the cases
# for Invoke-Native and Start-Held/Stop-Held start real processes: short pwsh stand-ins that exit
# or sleep, bounded by those functions' own deadlines and killed by object at the end at the
# latest. Junctions the tests make are tracked and removed as links; the temp folder (ours,
# uniquely named) is removed at the end, and any cleanup failure fails the run. Exits 1 when any
# case fails.
#
#   pwsh scripts/windows-sandbox/run.test.ps1
Set-StrictMode -Version 3.0
$ErrorActionPreference = 'Stop'

$failures = 0
$caseNo = 0
$pwsh = (Get-Process -Id $PID).Path
$children = [Collections.Generic.List[Diagnostics.Process]]::new()
$links = [Collections.Generic.List[string]]::new()
$tmp = Join-Path ([IO.Path]::GetTempPath()) ("fazai sandbox test $([char]0xE7)$([char]0xE3)o & 'q' " + [guid]::NewGuid().ToString('N'))

function Assert-True([bool]$Cond, [string]$Message) {
    if (-not $Cond) { throw $Message }
}

function Assert-Throws([scriptblock]$Body, [string]$Pattern) {
    $threw = $false
    try { & $Body }
    catch {
        $threw = $true
        if ("$_" -notmatch $Pattern) { throw "expected an error matching '$Pattern', got: $_" }
    }
    Assert-True $threw "expected an error matching '$Pattern', got none"
}

# Parser gate: every script parses, and the two that run never build code from strings, kill by
# name, delete recursively or remove items through the provider.
$gateBanned = 'Invoke-Expression', 'iex', 'cmd', 'cmd.exe', 'Stop-Process', 'kill', 'Remove-Item', 'rm', 'del', 'rd', 'rmdir', 'Invoke-Command'
foreach ($gateName in 'run.ps1', 'inside.ps1', 'run.test.ps1', 'inside.test.ps1') {
    try {
        $gateErrors = $null
        $gateAst = [Management.Automation.Language.Parser]::ParseFile((Join-Path $PSScriptRoot $gateName), [ref]$null, [ref]$gateErrors)
        Assert-True (@($gateErrors).Count -eq 0) "parse errors: $(@($gateErrors) -join '; ')"
        if ($gateName -in 'run.ps1', 'inside.ps1') {
            foreach ($c in $gateAst.FindAll({ $args[0] -is [Management.Automation.Language.CommandAst] }, $true)) {
                Assert-True ($c.GetCommandName() -notin $gateBanned) "uses $($c.GetCommandName()) at line $($c.Extent.StartLineNumber)"
                foreach ($e in $c.CommandElements) {
                    if ($e -is [Management.Automation.Language.CommandParameterAst]) {
                        Assert-True ($e.ParameterName -notin 'Recurse', 'IM') "passes -$($e.ParameterName) at line $($e.Extent.StartLineNumber)"
                    }
                }
            }
            Assert-True ($gateAst.Extent.Text -notmatch "'/IM'|-Recurse") 'kills by image name or deletes recursively'
            # The mocks below share the script scope with run.ps1's functions: run.ps1 must not use
            # the mock state's name.
            Assert-True ($gateAst.Extent.Text -notmatch '\$m\b') 'uses $m, the mock state of the tests'
        }
        # Cleanup sits in finally blocks, so it also runs when a run is interrupted.
        $gateFinally = @{
            'run.ps1'    = @{ 'Invoke-Native' = @('Stop-Owned'); 'Invoke-SandboxRun' = @("'stop'", 'Stop-Held', '[IO.File]::Delete', '[IO.Directory]::Delete') }
            'inside.ps1' = @{ 'Invoke-TestBinary' = @('Stop-Owned $k', 'Stop-Owned $p'); 'Invoke-Inside' = @('Move-Item') }
        }
        if ($gateFinally.ContainsKey($gateName)) {
            foreach ($fn in $gateFinally[$gateName].Keys) {
                $def = @($gateAst.FindAll({ param($n) $n -is [Management.Automation.Language.FunctionDefinitionAst] -and $n.Name -eq $fn }, $true))
                Assert-True ($def.Count -eq 1) "no function $fn"
                $finallyText = (@($def[0].FindAll({ param($n) $n -is [Management.Automation.Language.TryStatementAst] -and $null -ne $n.Finally }, $true)) |
                        ForEach-Object { $_.Finally.Extent.Text }) -join "`n"
                foreach ($want in $gateFinally[$gateName][$fn]) {
                    Assert-True ($finallyText.Contains($want)) "$fn does not clean up with $want in a finally block"
                }
            }
        }
        Write-Host "ok   parse $gateName"
    }
    catch {
        $failures++
        Write-Host "FAIL parse $gateName`n     $_"
    }
}

. (Join-Path $PSScriptRoot 'run.ps1')
$repo = (Resolve-Path -LiteralPath (Join-Path $PSScriptRoot '..' '..')).ProviderPath
$realInvokeNative = ${function:Invoke-Native}
$realStartHeld = ${function:Start-Held}
$realStopHeld = ${function:Stop-Held}

$m = @{}
function Reset-Mock {
    $m.Clear()
    $m.Calls = [Collections.Generic.List[object]]::new()
    $m.ListOutput = '{"WindowsSandboxEnvironments":[]}'
    $m.Exit = @{}
    $m.CompileFailOn = ''
    $m.StartOutput = $null
    $m.StartWrap = $false
    $m.StartThrows = $false
    $m.StartId = $null
    $m.Config = $null
    $m.Guest = $true
    $m.Mutate = $null
    $m.DoneMode = 'json'
    $m.DoneText = ''
    $m.Held = 0
    $m.HeldStopped = 0
}

# A junction the tests own: removed as a link at the end, never discovered by a walk.
function New-TestJunction([string]$Path, [string]$Target) {
    $null = New-Item -ItemType Junction -Path $Path -Target $Target
    $links.Add($Path)
}

# Plays the guest at wsb start: reads run.json through the bin mapping and writes passing results
# for exactly the tests it names into the results mapping. Mutate changes them first.
function Write-Guest {
    $folders = @($m.Config.Configuration.MappedFolders.MappedFolder)
    $bin = $folders[0].HostFolder
    $results = $folders[1].HostFolder
    $plan = [IO.File]::ReadAllText((Join-Path $bin 'run.json')) | ConvertFrom-Json
    $packages = @(foreach ($p in $plan.packages) {
            $tests = ($p.run -replace '^\^\(?', '' -replace '\)?\$$', '') -split '\|'
            $log = (($tests | ForEach-Object { "=== RUN   $_`n--- PASS: $_ (0.01s)" }) -join "`n") + "`nPASS`n"
            [IO.File]::WriteAllText((Join-Path $results "$($p.name).log"), $log)
            [IO.File]::WriteAllText((Join-Path $results "$($p.name).err"), '')
            [ordered]@{ name = $p.name; exit = 0; timedOut = $false }
        })
    $done = [ordered]@{
        nonce = $plan.nonce; status = 'ok'; reason = ''
        identity = [ordered]@{ Sid = 'S-1-5-21-11-22-33-504'; Domain = 'SANDBOX'; Name = 'WDAGUtilityAccount'; Machine = 'SANDBOX' }
        packages = $packages
    }
    if ($m.Mutate) { & $m.Mutate $done $results }
    $json = $done | ConvertTo-Json -Depth 5
    switch ($m.DoneMode) {
        'json' { [IO.File]::WriteAllText((Join-Path $results 'done.json'), $json) }
        'wrap' { [IO.File]::WriteAllText((Join-Path $results 'done.json'), "[$json]") }
        'raw' { [IO.File]::WriteAllText((Join-Path $results 'done.json'), $m.DoneText) }
    }
}

function Invoke-Native([string]$FilePath, [string[]]$ArgumentList, [int]$TimeoutSeconds, [hashtable]$Environment = @{}, [string]$WorkingDirectory = '') {
    $m.Calls.Add([pscustomobject]@{ Tool = $FilePath; Args = $ArgumentList; Timeout = $TimeoutSeconds; Env = $Environment; Dir = $WorkingDirectory })
    $key = "$FilePath $($ArgumentList[0])"
    $exit = if ($m.Exit.ContainsKey($key)) { $m.Exit[$key] } else { 0 }
    $out = ''
    switch ($key) {
        'go test' {
            if ($ArgumentList[-1] -eq $m.CompileFailOn) { $exit = 1 }
            if ($exit -eq 0) { [IO.File]::WriteAllBytes($ArgumentList[3], [byte[]](0x4d, 0x5a)) }
        }
        'wsb list' { $out = $m.ListOutput }
        'wsb start' {
            Assert-True ($ArgumentList.Count -eq 6 -and $ArgumentList[1] -ceq '--id' -and $ArgumentList[3] -ceq '--config' -and $ArgumentList[5] -ceq '--raw') "start args: $($ArgumentList -join ' ')"
            $m.StartId = $ArgumentList[2]
            $m.Config = [xml]$ArgumentList[4]
            if ($m.StartThrows) { throw 'wsb start did not finish within 300 seconds' }
            if ($exit -eq 0) {
                if ($m.Guest) { Write-Guest }
                $reply = "{`"Id`":`"$($m.StartId.ToUpperInvariant())`"}"
                if ($m.StartWrap) { $reply = "[$reply]" }
                $out = if ($null -ne $m.StartOutput) { $m.StartOutput } else { $reply }
            }
        }
        'wsb stop' {}
        default { throw "unexpected call: $FilePath $($ArgumentList -join ' ')" }
    }
    [pscustomobject]@{ ExitCode = $exit; Output = $out; Error = '' }
}

function Start-Held([string]$FilePath, [string[]]$ArgumentList) {
    $m.Calls.Add([pscustomobject]@{ Tool = "$FilePath (held)"; Args = $ArgumentList; Timeout = 0; Env = @{}; Dir = '' })
    $m.Held++
    'held token'
}

function Stop-Held($Process) {
    Assert-True ($Process -ceq 'held token') "stopped $Process"
    $m.HeldStopped++
}

function Calls([string]$Tool, [string]$Verb) { @($m.Calls | Where-Object { $_.Tool -eq $Tool -and (-not $Verb -or $_.Args[0] -eq $Verb) }) }

function Get-RunDir([string]$Out) { @(Get-ChildItem -LiteralPath $Out -Directory -Filter 'fazai-sandbox-*') }

function Format-Calls($List) { (@($List) | ForEach-Object { $_.Args -join ' ' }) -join '; ' }

# What every case must leave behind, failures included: the caller's files untouched, at most our
# own run folder (without bin), our sandbox stopped exactly once and nobody else's, connect ended.
function Assert-Invariants([string]$Out) {
    Assert-True ([IO.File]::ReadAllText((Join-Path $Out 'keep.txt')) -eq 'mine') 'keep.txt changed'
    Assert-True ([IO.File]::ReadAllText((Join-Path $Out 'keep dir\x.txt')) -eq 'mine') 'keep dir changed'
    $extra = @(Get-ChildItem -LiteralPath $Out -Force | Where-Object { $_.Name -notin 'keep.txt', 'keep dir' })
    Assert-True ($extra.Count -le 1) "unexpected entries in Out: $((@($extra) | ForEach-Object Name) -join ', ')"
    foreach ($e in $extra) {
        Assert-True ($e.Name -cmatch '^fazai-sandbox-[0-9a-f]{32}$') "unexpected entry in Out: $($e.Name)"
        Assert-True (-not (Test-Path -LiteralPath (Join-Path $e.FullName 'bin'))) 'bin left behind'
    }
    $stops = @(Calls 'wsb' 'stop')
    if ($m.StartId) {
        Assert-True ($m.StartId -cmatch '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$') "start id $($m.StartId)"
        Assert-True ($stops.Count -eq 1 -and ($stops[0].Args -join ' ') -ceq "stop --id $($m.StartId)") "stops: $(Format-Calls $stops)"
    }
    else { Assert-True ($stops.Count -eq 0) "stopped a sandbox this run did not start: $(Format-Calls $stops)" }
    Assert-True ($m.Held -le 1 -and $m.HeldStopped -eq $m.Held) "connect started $($m.Held), stopped $($m.HeldStopped)"
}

function Test-Case([string]$Name, [scriptblock]$Body) {
    Reset-Mock
    $script:caseNo++
    $out = Join-Path $tmp "out $caseNo"
    $null = New-Item -ItemType Directory -Path $out
    [IO.File]::WriteAllText((Join-Path $out 'keep.txt'), 'mine')
    $null = New-Item -ItemType Directory -Path (Join-Path $out 'keep dir')
    [IO.File]::WriteAllText((Join-Path $out 'keep dir\x.txt'), 'mine')
    $cgo = [Environment]::GetEnvironmentVariable('CGO_ENABLED')
    try {
        & $Body $out
        Assert-Invariants $out
        Assert-True ([Environment]::GetEnvironmentVariable('CGO_ENABLED') -ceq $cgo) 'CGO_ENABLED changed'
        Write-Host "ok   $Name"
    }
    catch {
        $script:failures++
        Write-Host "FAIL $Name`n     $_"
    }
}

function Invoke-Run([string]$Out, [int]$Timeout = 10) {
    Invoke-SandboxRun -Out $Out -TimeoutSeconds $Timeout -PollMilliseconds 20 3>$null 6>$null
}

function Test-Fails([string]$Name, [string]$Pattern, [scriptblock]$Setup) {
    Test-Case $Name {
        param($out)
        & $Setup $out
        Assert-Throws { Invoke-Run $out 2 } $Pattern
    }
}

$null = New-Item -ItemType Directory -Path $tmp
try {
    Test-Case 'happy path: compiles the allowlist, configures, starts and stops its own sandbox' {
        param($out)
        Invoke-Run $out
        $run = @(Get-RunDir $out)[0].FullName
        $go = @(Calls 'go')
        Assert-True ($go.Count -eq $SandboxTests.Count) "go calls: $($go.Count)"
        for ($i = 0; $i -lt $SandboxTests.Count; $i++) {
            $want = @('test', '-c', '-o', (Join-Path $run "bin\$($SandboxTests[$i].Name).test.exe"), $SandboxTests[$i].Package)
            Assert-True (($go[$i].Args -join '|') -ceq ($want -join '|')) "go args: $($go[$i].Args -join ' ')"
            Assert-True ($go[$i].Env.CGO_ENABLED -ceq '0' -and $go[$i].Env.Count -eq 1) 'child env is not CGO_ENABLED=0 only'
            Assert-True ($go[$i].Dir -ceq $repo -and $go[$i].Timeout -gt 0) "go dir/timeout: $($go[$i].Dir) $($go[$i].Timeout)"
        }
        $order = @($m.Calls | Where-Object Tool -ne 'go' | ForEach-Object { "$($_.Tool) $($_.Args[0])" }) -join ','
        Assert-True ($order -ceq 'wsb list,wsb start,wsb (held) connect,wsb stop') "wsb order: $order"
        Assert-True (@($m.Calls | Where-Object { $_.Tool -eq 'wsb' -and $_.Timeout -le 0 }).Count -eq 0) 'an unbounded wsb call'
        $held = @(Calls 'wsb (held)')
        Assert-True ($held.Count -eq 1 -and ($held[0].Args -join ' ') -ceq "connect --id $($m.StartId)") 'connect args'
        $c = $m.Config.Configuration
        $names = @($c.ChildNodes | ForEach-Object Name) -join ','
        Assert-True ($names -ceq 'Networking,vGPU,ClipboardRedirection,AudioInput,VideoInput,PrinterRedirection,MappedFolders,LogonCommand') "config elements: $names"
        foreach ($n in 'Networking', 'vGPU', 'ClipboardRedirection', 'AudioInput', 'VideoInput', 'PrinterRedirection') {
            Assert-True ($c.$n -ceq 'Disable') "$n is $($c.$n)"
        }
        $f = @($c.MappedFolders.ChildNodes)
        Assert-True ($f.Count -eq 2) "mapped folders: $($f.Count)"
        Assert-True ($f[0].HostFolder -ceq (Join-Path $run 'bin') -and $f[0].SandboxFolder -ceq 'C:\fazai\bin' -and $f[0].ReadOnly -ceq 'true') 'bin mapping'
        Assert-True ($f[1].HostFolder -ceq (Join-Path $run 'results') -and $f[1].SandboxFolder -ceq 'C:\fazai\results' -and $f[1].ReadOnly -ceq 'false') 'results mapping'
        Assert-True ($c.LogonCommand.Command -ceq 'powershell.exe -NoProfile -ExecutionPolicy Bypass -File C:\fazai\bin\inside.ps1') 'logon command'
        Assert-True (Test-Path -LiteralPath (Join-Path $run 'results\winhud.log')) 'results not kept'
    }

    Test-Case 'the default Out is the temp folder' {
        param($out)
        $param = @((Get-Command (Join-Path $PSScriptRoot 'run.ps1')).ScriptBlock.Ast.ParamBlock.Parameters |
                Where-Object { $_.Name.VariablePath.UserPath -eq 'Out' })
        Assert-True ($param.Count -eq 1 -and $param[0].DefaultValue.Extent.Text -ceq '[IO.Path]::GetTempPath()') 'default Out changed'
        $null = Resolve-OutFolder ([IO.Path]::GetTempPath())
    }

    # Out paths refused by their text, before anything looks them up: no network or provider access.
    foreach ($bad in '\\localhost\C$\Windows', '//localhost/C$/Windows', '\\?\C:\Windows', '\\.\C:\Windows', 'C:relative',
        'relative\dir', '.\here', 'HKCU:\Software', 'FileSystem::C:\Windows', 'C:/Windows', 'C:\Windows/System32', '') {
        Test-Case "Out '$bad' is refused by its text" {
            param($out)
            Assert-Throws { Invoke-Run $bad } 'not an absolute path on a local drive'
            Assert-True ($m.Calls.Count -eq 0) 'calls were made'
        }
    }
    Test-Case 'a missing Out runs nothing' {
        param($out)
        Assert-Throws { Invoke-Run (Join-Path $out 'missing') } 'not an existing local folder'
        Assert-True ($m.Calls.Count -eq 0) 'calls were made'
    }
    Test-Case 'a file as Out runs nothing' {
        param($out)
        Assert-Throws { Invoke-Run (Join-Path $out 'keep.txt') } 'not an existing local folder'
        Assert-True ($m.Calls.Count -eq 0) 'calls were made'
    }
    Test-Case 'an Out reached through a junction runs nothing' {
        param($out)
        $link = Join-Path $tmp "junction out $caseNo"
        New-TestJunction $link (Join-Path $out 'keep dir')
        Assert-Throws { Invoke-Run $link } 'is a link or junction'
        Assert-Throws { Invoke-Run (Join-Path $link 'inner') } 'not an existing local folder|is a link or junction'
        Assert-True ($m.Calls.Count -eq 0) 'calls were made'
    }

    Test-Case 'a compile failure starts no sandbox and removes what it compiled' {
        param($out)
        $m.CompileFailOn = './internal/desktop/uia'
        Assert-Throws { Invoke-Run $out } 'go test failed \(exit 1\)'
        Assert-True (@(Calls 'wsb').Count -eq 0) 'wsb was called'
    }
    Test-Fails 'a running sandbox is left alone' 'already running' {
        param($out) $m.ListOutput = '{"WindowsSandboxEnvironments":[{"Id":"8f1c0a52-0000-4000-8000-000000000001"}]}'
    }
    Test-Fails 'an unknown wsb list answer fails' "doesn't understand" { param($out) $m.ListOutput = '{"Sandboxes":[]}' }
    Test-Fails 'a singleton array wsb list answer fails' "doesn't understand" { param($out) $m.ListOutput = '[{"WindowsSandboxEnvironments":[]}]' }
    Test-Fails 'a string environment list fails' "doesn't understand" { param($out) $m.ListOutput = '{"WindowsSandboxEnvironments":"none"}' }
    Test-Fails 'an object environment list fails' "doesn't understand" { param($out) $m.ListOutput = '{"WindowsSandboxEnvironments":{}}' }
    Test-Fails 'a null environment list fails' "doesn't understand" { param($out) $m.ListOutput = '{"WindowsSandboxEnvironments":null}' }
    Test-Fails 'a non-JSON wsb list answer fails' "doesn't understand" { param($out) $m.ListOutput = 'Id Status' }
    Test-Fails 'a failing wsb list fails' 'wsb list failed' { param($out) $m.Exit['wsb list'] = 1 }
    # From here on the run chose an id and passed it to start: it must stop exactly that id.
    Test-Fails 'a failing wsb start still stops the chosen id' 'wsb start failed' { param($out) $m.Exit['wsb start'] = 1 }
    Test-Fails 'a wsb start that times out still stops the chosen id' 'did not finish within 300' { param($out) $m.StartThrows = $true }
    Test-Fails 'a foreign id from wsb start is never stopped' 'did not confirm' { param($out) $m.StartOutput = '{"Id":"8f1c0a52-0000-4000-8000-000000000001"}' }
    Test-Fails 'a malformed wsb start reply stops the chosen id' 'did not confirm' { param($out) $m.StartOutput = 'started' }
    Test-Fails 'a singleton array start reply with the real id is refused' 'did not confirm' { param($out) $m.StartWrap = $true }
    Test-Fails 'an array start id is refused' 'did not confirm' { param($out) $m.StartOutput = '{"Id":["x"]}' }
    Test-Fails 'a guest that never finishes times out and is stopped' 'did not finish within 2 seconds' { param($out) $m.DoneMode = 'none' }
    Test-Fails 'a failing wsb stop fails the run' 'cleanup failed.*stop sandbox' { param($out) $m.Exit['wsb stop'] = 1 }
    Test-Fails 'a start failure and a stop failure are both reported' 'wsb start failed.*cleanup failed.*stop sandbox' {
        param($out) $m.Exit['wsb start'] = 1; $m.Exit['wsb stop'] = 1
    }

    Test-Fails 'results from another run are refused' 'another run' { param($out) $m.Mutate = { param($d) $d.nonce = '0' * 32 } }
    Test-Fails 'malformed done.json is refused' 'not valid JSON' { param($out) $m.DoneMode = 'raw'; $m.DoneText = '{"nonce":' }
    Test-Fails 'a non-object done.json is refused' 'has no nonce' { param($out) $m.DoneMode = 'raw'; $m.DoneText = '[1,2]' }
    Test-Fails 'a singleton array of a valid done.json is refused' 'has no nonce' { param($out) $m.DoneMode = 'wrap' }
    Test-Fails 'an oversized done.json is refused' 'larger than' { param($out) $m.DoneMode = 'raw'; $m.DoneText = ' ' * 70KB }
    Test-Fails 'a done.json folder is refused' 'not a plain file' {
        param($out) $m.DoneMode = 'none'; $m.Mutate = { param($d, $r) $null = New-Item -ItemType Directory -Path (Join-Path $r 'done.json') }
    }
    Test-Fails 'a refused guest fails' "ended with 'refused'" { param($out) $m.Mutate = { param($d) $d.status = 'refused'; $d.reason = 'not the sandbox' } }
    Test-Case 'guest text is sanitized in messages' {
        param($out)
        $m.Mutate = { param($d) $d.status = "ok$([char]0x202E)$([char]0x1B)[31m"; $d.reason = "x$([char]0x200B)y" }
        $msg = ''
        try { Invoke-Run $out } catch { $msg = "$_" }
        Assert-True ($msg -match "ended with 'ok\?\?\[31m': x\?y") "message: $msg"
    }
    Test-Fails 'another RID fails' 'not Windows Sandbox' { param($out) $m.Mutate = { param($d) $d.identity.Sid = 'S-1-5-21-11-22-33-500' } }
    Test-Fails 'a SID with a trailing newline fails' 'not Windows Sandbox' { param($out) $m.Mutate = { param($d) $d.identity.Sid = "S-1-5-21-11-22-33-504`n" } }
    Test-Fails 'another name fails' 'not Windows Sandbox' { param($out) $m.Mutate = { param($d) $d.identity.Name = 'Administrator' } }
    Test-Fails 'a domain account fails' 'not Windows Sandbox' { param($out) $m.Mutate = { param($d) $d.identity.Domain = 'CORP' } }
    Test-Fails 'an empty machine fails' 'not Windows Sandbox' { param($out) $m.Mutate = { param($d) $d.identity.Domain = ''; $d.identity.Machine = '' } }
    Test-Fails 'a missing identity fails' 'has no identity' { param($out) $m.Mutate = { param($d) $d.Remove('identity') } }
    # Array-wrapped scalars: PowerShell comparisons against arrays filter instead of failing.
    Test-Fails 'an array nonce fails' 'invalid nonce' { param($out) $m.Mutate = { param($d) $d.nonce = @($d.nonce) } }
    Test-Fails 'an array status fails' 'invalid status' { param($out) $m.Mutate = { param($d) $d.status = @('ok') } }
    Test-Fails 'an array identity fails' 'invalid identity' { param($out) $m.Mutate = { param($d) $d.identity = @($d.identity) } }
    Test-Fails 'an array SID fails' 'invalid Sid' { param($out) $m.Mutate = { param($d) $d.identity.Sid = @($d.identity.Sid) } }
    Test-Fails 'an array machine fails' 'invalid Machine' { param($out) $m.Mutate = { param($d) $d.identity.Machine = @('SANDBOX') } }
    Test-Fails 'an array exit fails' 'invalid exit' { param($out) $m.Mutate = { param($d) $d.packages[1].exit = @(0) } }
    Test-Fails 'an empty array exit fails' 'invalid exit' { param($out) $m.Mutate = { param($d) $d.packages[1].exit = @() } }
    Test-Fails 'an array timedOut fails' 'invalid timedOut' { param($out) $m.Mutate = { param($d) $d.packages[0].timedOut = @($false) } }
    Test-Fails 'an object packages fails' 'invalid packages' { param($out) $m.Mutate = { param($d) $d.packages = $d.packages[0] } }
    Test-Fails 'an array package name fails' 'invalid name' { param($out) $m.Mutate = { param($d) $d.packages[0].name = @('win32') } }
    Test-Fails 'a missing package fails' 'lists 4 packages' { param($out) $m.Mutate = { param($d) $d.packages = @($d.packages[0..3]) } }
    Test-Fails 'packages out of order fail' 'package 0 is uia' {
        param($out) $m.Mutate = { param($d) $d.packages = @($d.packages[1], $d.packages[0]) + @($d.packages[2..4]) }
    }
    Test-Fails 'a nonzero exit fails' 'uia exited with 1' { param($out) $m.Mutate = { param($d) $d.packages[1].exit = 1 } }
    Test-Fails 'a string exit fails' 'invalid exit' { param($out) $m.Mutate = { param($d) $d.packages[1].exit = '0' } }
    Test-Fails 'a null exit fails' 'invalid exit' { param($out) $m.Mutate = { param($d) $d.packages[1].exit = $null } }
    Test-Fails 'a timed-out binary fails' 'win32 timed out' { param($out) $m.Mutate = { param($d) $d.packages[0].timedOut = $true } }
    Test-Fails 'a string timedOut fails' 'invalid timedOut' { param($out) $m.Mutate = { param($d) $d.packages[0].timedOut = 'False' } }
    Test-Fails 'a missing log fails' 'left no winhud.log' { param($out) $m.Mutate = { param($d, $r) [IO.File]::Delete((Join-Path $r 'winhud.log')) } }
    Test-Fails 'a missing stderr log fails' 'left no win32.err' { param($out) $m.Mutate = { param($d, $r) [IO.File]::Delete((Join-Path $r 'win32.err')) } }
    Test-Fails 'a log that is a junction fails' 'not a plain file' {
        param($out)
        $m.Mutate = {
            param($d, $r)
            $target = Join-Path $tmp "junction target $caseNo"
            $null = New-Item -ItemType Directory -Path $target
            $link = Join-Path $r 'uia.log'
            [IO.File]::Delete($link)
            New-TestJunction $link $target
        }
    }
    Test-Fails 'a skipped subtest fails' 'failed or was skipped' {
        param($out) $m.Mutate = { param($d, $r) [IO.File]::WriteAllText((Join-Path $r 'uia.log'), "--- PASS: TestSandboxActions (0.01s)`n    --- SKIP: TestSandboxActions/x (0.00s)`n--- PASS: TestSandboxPasswordNotRead (0.01s)`nPASS`n") }
    }
    Test-Fails 'a failed test fails' 'failed or was skipped' {
        param($out) $m.Mutate = { param($d, $r) [IO.File]::WriteAllText((Join-Path $r 'win32.log'), "--- FAIL: TestOther (0.00s)`n--- PASS: TestSandboxInput (0.01s)`nPASS`n") }
    }
    Test-Fails 'a panic on stderr fails' 'failed or was skipped' {
        param($out) $m.Mutate = { param($d, $r) [IO.File]::WriteAllText((Join-Path $r 'winhud.err'), "panic: boom`n") }
    }
    Test-Fails 'no tests to run fails' 'failed or was skipped' {
        param($out) $m.Mutate = { param($d, $r) [IO.File]::WriteAllText((Join-Path $r 'win32.log'), "testing: warning: no tests to run`n--- PASS: TestSandboxInput (0.01s)`nPASS`n") }
    }
    Test-Fails 'a named test that did not run fails' 'TestSandboxPasswordNotRead did not pass' {
        param($out) $m.Mutate = { param($d, $r) [IO.File]::WriteAllText((Join-Path $r 'uia.log'), "--- PASS: TestSandboxActions (0.01s)`nPASS`n") }
    }
    Test-Fails 'a winhud test that did not run fails' 'TestSandboxHUD did not pass' {
        param($out) $m.Mutate = { param($d, $r) [IO.File]::WriteAllText((Join-Path $r 'winhud.log'), "--- PASS: TestRunShowsAQuestionWithoutActivationAndCleansUp (0.01s)`nPASS`n") }
    }
    Test-Fails 'a log without the final PASS fails' 'did not end with PASS' {
        param($out) $m.Mutate = { param($d, $r) [IO.File]::WriteAllText((Join-Path $r 'win32.log'), "--- PASS: TestSandboxInput (0.01s)`n") }
    }
    Test-Fails 'output after the final PASS fails' 'did not end with PASS' {
        param($out) $m.Mutate = { param($d, $r) [IO.File]::WriteAllText((Join-Path $r 'win32.log'), "--- PASS: TestSandboxInput (0.01s)`nPASS`nok`n") }
    }
    Test-Fails 'an oversized log fails' 'larger than' {
        param($out) $m.Mutate = { param($d, $r) [IO.File]::WriteAllText((Join-Path $r 'winsys.err'), ' ' * (8MB + 1)) }
    }

    Test-Case 'the config escapes characters that are markup' {
        param($out)
        $x = [xml](New-SandboxConfig 'C:\a<b>"c&d''e' 'C:\r]]>s')
        $f = @($x.Configuration.MappedFolders.ChildNodes)
        Assert-True ($f[0].HostFolder -ceq 'C:\a<b>"c&d''e' -and $f[1].HostFolder -ceq 'C:\r]]>s') 'paths did not round-trip'
        Assert-True (@($x.SelectNodes('//MappedFolder')).Count -eq 2) 'markup injected'
    }
    Test-Case 'run patterns name exact tests' {
        param($out)
        Assert-True ((Get-RunPattern @('TestA')) -ceq '^TestA$') 'single'
        Assert-True ((Get-RunPattern @('TestA', 'TestB')) -ceq '^(TestA|TestB)$') 'several'
    }
    Test-Case 'nonces are fresh lowercase hex' {
        param($out)
        $a = New-Nonce
        Assert-True ($a -cmatch '^[0-9a-f]{32}\z' -and $a -cne (New-Nonce)) "nonce $a"
    }
    Test-Case 'cleanup failures are reported with the first error, never dropped' {
        param($out)
        $errs = [Collections.Generic.List[string]]::new()
        Assert-NoErrors $null $errs # nothing to report: no throw
        $errs.Add('x did not exit')
        Assert-Throws { Assert-NoErrors 'first' $errs } '^first; cleanup failed: x did not exit$'
        Assert-Throws { Assert-NoErrors $null $errs } '^cleanup failed: x did not exit$'
        Assert-Throws { Assert-NoErrors 'first' ([Collections.Generic.List[string]]::new()) } '^first$'
    }

    # Real processes from here: short pwsh stand-ins, each bounded by the function under test.
    Test-Case 'Invoke-Native passes literal arguments and a child-only environment' {
        param($out)
        $echo = Join-Path $tmp 'echo args.ps1'
        [IO.File]::WriteAllText($echo, 'foreach ($a in $args) { [Console]::Out.WriteLine("<$a>") }; [Console]::Out.WriteLine("cgo=$env:CGO_ENABLED")')
        $odd = @('a b', '<C a="x &amp; y">', "it's ç", 'tail\')
        $r = & $realInvokeNative $pwsh (@('-NoProfile', '-NonInteractive', '-File', $echo) + $odd) 60 @{ CGO_ENABLED = '0' }
        $want = (($odd | ForEach-Object { "<$_>" }) + 'cgo=0') -join "`n"
        Assert-True ($r.ExitCode -eq 0 -and ($r.Output -replace "`r", '').TrimEnd() -ceq $want) "output: $($r.Output)"
    }
    Test-Case 'Invoke-Native reports the exit code' {
        param($out)
        $r = & $realInvokeNative $pwsh @('-NoProfile', '-NonInteractive', '-Command', 'exit 3') 60
        Assert-True ($r.ExitCode -eq 3) "exit $($r.ExitCode)"
    }
    Test-Case 'Invoke-Native kills what passes its deadline' {
        param($out)
        $pidFile = Join-Path $tmp 'child.pid'
        $cmd = "Set-Content -LiteralPath '$($pidFile.Replace("'", "''"))' -Value `$PID; Start-Sleep -Seconds 120"
        $sw = [Diagnostics.Stopwatch]::StartNew()
        Assert-Throws { & $realInvokeNative $pwsh @('-NoProfile', '-NonInteractive', '-Command', $cmd) 15 } 'did not finish within 15 seconds'
        Assert-True ($sw.Elapsed.TotalSeconds -lt 60) "took $($sw.Elapsed)"
        Assert-True (Test-Path -LiteralPath $pidFile) 'the child never started'
        $childId = [int][IO.File]::ReadAllText($pidFile).Trim()
        Assert-True ($null -eq (Get-Process -Id $childId -ErrorAction SilentlyContinue)) "child $childId still running"
    }
    Test-Case 'Stop-Held ends the process Start-Held returned' {
        param($out)
        $p = & $realStartHeld $pwsh @('-NoProfile', '-NonInteractive', '-Command', 'Start-Sleep -Seconds 120')
        $watch = [Diagnostics.Process]::GetProcessById($p.Id)
        $children.Add($watch)
        & $realStopHeld $p
        Assert-True ($watch.WaitForExit(5000)) 'still running'
    }
}
finally {
    foreach ($c in $children) {
        try {
            if (-not $c.HasExited) {
                $c.Kill($true)
                if (-not $c.WaitForExit(10000)) { throw "process $($c.Id) did not exit" }
            }
        }
        catch {
            $failures++
            Write-Host "FAIL cleanup: stop process: $_"
        }
        finally { $c.Dispose() }
    }
    # Our junctions first, as links, so removing our own temp folder never follows one.
    foreach ($l in $links) {
        try { if (Test-Path -LiteralPath $l) { [IO.Directory]::Delete($l) } }
        catch {
            $failures++
            Write-Host "FAIL cleanup: remove junction ${l}: $_"
        }
    }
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
