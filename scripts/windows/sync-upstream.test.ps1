#!/usr/bin/env pwsh
#Requires -Version 7.0
# Tests for sync-upstream.ps1 with git, go, gofmt, docker and build.ps1 replaced by mocks: no
# repository is touched, nothing is fetched or merged and no container runs. The script is copied
# into a fresh temp checkout whose path has spaces and non-ASCII characters, and the temp
# directory (ours, uniquely named) is removed at the end. Exits 1 when any case fails.
#
#   pwsh scripts/windows/sync-upstream.test.ps1
Set-StrictMode -Version 3.0
$ErrorActionPreference = 'Stop'

# Every PowerShell script of the real checkout must parse before any case runs: a parse error
# (such as a function named after a keyword) would otherwise surface as unrelated case failures.
$scriptsDir = Join-Path $PSScriptRoot '..'
$parsed = @(Get-ChildItem -LiteralPath $scriptsDir -Recurse -File -Filter '*.ps1')
if ($parsed.Count -eq 0) { Write-Host "no .ps1 files found under $scriptsDir"; exit 1 }
$parseErrors = 0
foreach ($file in $parsed) {
    $tokens = $null
    $errors = $null
    [void][System.Management.Automation.Language.Parser]::ParseFile($file.FullName, [ref]$tokens, [ref]$errors)
    foreach ($e in @($errors)) {
        $parseErrors++
        Write-Host "PARSE $($file.FullName):$($e.Extent.StartLineNumber):$($e.Extent.StartColumnNumber): $($e.Message)"
    }
}
if ($parseErrors -gt 0) {
    Write-Host "$parseErrors parse error(s) in $($parsed.Count) script(s); no cases ran"
    exit 1
}
Write-Host "parsed $($parsed.Count) script(s) without errors"

$source = Join-Path $PSScriptRoot 'sync-upstream.ps1'
$tmp = Join-Path ([IO.Path]::GetTempPath()) ("fazai sync test ção " + [guid]::NewGuid().ToString('N'))
$root = Join-Path $tmp 'check out'
$syncScript = Join-Path $root 'scripts\windows\sync-upstream.ps1'
$callerDir = Join-Path $tmp 'caller dir'
$failures = 0

$syncHeadOid = '1' * 40 # HEAD
$syncUpstreamOid = '2' * 40 # upstream
$syncBaseOid = '3' * 40 # merge base
$syncFetchedOid = '4' * 40 # new upstream commit, as the remote names it
$syncRewrittenOid = '5' * 40 # what a configured remote.origin.fetch refspec would write

# Read by the mocks without a scope modifier: they run inside sync-upstream.ps1's scope chain,
# where $script: would mean that script's own scope. Only its contents change.
$fsMock = @{}

function Reset-Mock {
    $fsMock.Clear()
    $fsMock.Git = [System.Collections.Generic.List[object]]::new()
    $fsMock.Go = [System.Collections.Generic.List[object]]::new()
    $fsMock.Docker = [System.Collections.Generic.List[object]]::new()
    $fsMock.Build = [System.Collections.Generic.List[string]]::new()
    $fsMock.Remotes = @('origin', 'fork')
    $fsMock.Refs = @{ 'HEAD' = $syncHeadOid; 'refs/remotes/origin/main' = $syncUpstreamOid; 'v1' = $syncBaseOid }
    $fsMock.Branch = 'win'
    $fsMock.Status = @()
    $fsMock.Log = @("abc1234 add tray`e[31m colour", 'def5678 fix capture')
    $fsMock.Diff = @(((
                'M', 'internal/shared/a.go', 'M', 'internal/sp ace/b.go', 'M', 'internal/ui/gtk.go',
                'A', 'internal/desktop/win32/x_windows.go', 'M', 'internal/x/ignore.go', 'M', 'README.md',
                'A', 'internal/new/up.go', 'D', 'internal/old.go', 'A', "internal/evil`e[2J`u{202E}og.go") -join "`0") + "`0")
    $fsMock.Tracked = @((('internal/shared/a.go', 'internal/sp ace/b.go', 'internal/ui/gtk.go', 'internal/desktop/win32/x_windows.go',
                'internal/x/ignore.go', 'README.md') -join "`0") + "`0")
    $fsMock.Files = @{
        windows = @('internal/shared/a.go', 'internal/sp ace/b.go', 'internal/desktop/win32/x_windows.go')
        linux   = @('internal/shared/a.go', 'internal/sp ace/b.go', 'internal/ui/gtk.go')
    }
    $fsMock.Pure = @('fazai/internal/shared fmt', 'fazai/internal/ui github.com/diamondburned/gotk4/pkg/gtk/v4', '')
    $fsMock.Unmerged = @()
    $fsMock.Symrefs = @()
    $fsMock.LsRemote = @("$syncFetchedOid`trefs/heads/main")
    $fsMock.Rewritten = $false
    foreach ($k in 'FetchExit', 'AncestorExit', 'BuildExit', 'MergeExit', 'ListExit', 'VetExit', 'TestExit', 'GofmtExit', 'ImageExit', 'RunExit') { $fsMock[$k] = 0 }
    $fsMock.ShowRefExit = 1
    $fsMock.Gofmt = @()
    $fsMock.BuildFail = $false
    $fsMock.LockBuildDir = $false
}

function git {
    $a = @($args)
    $fsMock.Git.Add([pscustomobject]@{ Args = $a; Lazy = $env:GIT_NO_LAZY_FETCH })
    $global:LASTEXITCODE = 0
    switch ($a[0]) {
        'check-ref-format' { }
        'remote' { $fsMock.Remotes }
        'rev-parse' {
            if ($a[1] -eq '--abbrev-ref') { return $fsMock.Branch ?? 'HEAD' }
            $spec = $a[-1] -replace '\^\{commit\}$', ''
            if ($fsMock.Refs.ContainsKey($spec)) { $fsMock.Refs[$spec] } else { $global:LASTEXITCODE = 1 }
        }
        'symbolic-ref' {
            if ($a[-1] -ne 'HEAD') {
                if ($fsMock.Symrefs -contains $a[-1]) { 'refs/remotes/origin/other' } else { $global:LASTEXITCODE = 1 }
            }
            elseif ($fsMock.Branch) { $fsMock.Branch } else { $global:LASTEXITCODE = 1 }
        }
        'ls-remote' { $fsMock.LsRemote }
        'status' { $fsMock.Status }
        'merge-base' { if ($a[1] -eq '--is-ancestor') { $global:LASTEXITCODE = $fsMock.AncestorExit } else { $syncBaseOid } }
        'ls-files' { $fsMock.Tracked }
        'update-ref' {
            # Compare-and-swap like git: the expected old value (zeros: absent) must match.
            $cur = if ($fsMock.Refs.ContainsKey($a[-3])) { $fsMock.Refs[$a[-3]] } else { '0' * 40 }
            if ($cur -ne $a[-1]) { $global:LASTEXITCODE = 1 } else { $fsMock.Refs[$a[-3]] = $a[-2] }
        }
        'log' { $fsMock.Log }
        'diff' { if ($a -contains '--diff-filter=U') { $fsMock.Unmerged } else { $fsMock.Diff } }
        'fetch' {
            $global:LASTEXITCODE = $fsMock.FetchExit
            if ($fsMock.FetchExit -ne 0) { return }
            $fsMock.Refs[$a[-1]] = $a[-1] # the fetched commit now exists
            # Like real git: without an empty --refmap, remote.<name>.fetch rewrites the tracking ref.
            if ($a -notcontains '--refmap=') { $fsMock.Refs["refs/remotes/$($a[-2])/main"] = $syncRewrittenOid; $fsMock.Rewritten = $true }
        }
        'show-ref' { $global:LASTEXITCODE = $fsMock.ShowRefExit }
        'switch' { }
        'merge' {
            $global:LASTEXITCODE = $fsMock.MergeExit
            if ($fsMock.MergeExit -eq 0) { $fsMock.Refs['HEAD^2'] = $syncUpstreamOid }
        }
        default { throw "unexpected git call: $a" }
    }
}

function go {
    $a = @($args)
    $fsMock.Go.Add([pscustomobject]@{
            Args = $a; Goos = $env:GOOS; Cgo = $env:CGO_ENABLED; Proxy = $env:GOPROXY; NoProxy = $env:GONOPROXY; Toolchain = $env:GOTOOLCHAIN
            Work = $env:GOWORK; GoEnv = $env:GOENV; Flags = $env:GOFLAGS; Location = (Get-Location).ProviderPath
        })
    $global:LASTEXITCODE = 0
    switch ($a[0]) {
        'list' {
            if ($a[3] -like '*.Deps*') { return $fsMock.Pure }
            $global:LASTEXITCODE = $fsMock.ListExit
            foreach ($f in $fsMock.Files[$env:GOOS]) { "$(Join-Path $fsMock.Root (Split-Path -Parent $f))|$(Split-Path -Leaf $f)" }
        }
        'vet' { $global:LASTEXITCODE = $fsMock.VetExit }
        'test' { $global:LASTEXITCODE = $fsMock.TestExit }
        default { throw "unexpected go call: $a" }
    }
}

function gofmt { $global:LASTEXITCODE = $fsMock.GofmtExit; $fsMock.Gofmt }

function docker {
    $fsMock.Docker.Add(@($args))
    $global:LASTEXITCODE = if ($args[0] -eq 'image') { $fsMock.ImageExit } else { $fsMock.RunExit }
}

# Runs the script, returns its exit code and the report it wrote.
function Invoke-Sync([hashtable]$Params = @{}) {
    $report = Join-Path $callerDir ("report " + [guid]::NewGuid().ToString('N') + '.md')
    if (-not $Params.ContainsKey('Report')) { $Params.Report = $report }
    & $syncScript @Params 6>$null | Out-Null
    $code = $LASTEXITCODE
    $text = if (Test-Path -LiteralPath $report) { Get-Content -LiteralPath $report -Raw } else { '' }
    [pscustomobject]@{ Code = $code; Report = $text }
}

# Objects, never bare argument arrays, so @(...) around a single call cannot flatten its arguments.
function GitCalls([string]$Sub) { @($fsMock.Git | Where-Object { $_.Args[0] -eq $Sub }) }
function GoCalls([string]$Sub) { @($fsMock.Go | Where-Object { $_.Args[0] -eq $Sub }) }
function Assert-True([bool]$Cond, [string]$Message) { if (-not $Cond) { throw $Message } }
function Assert-Exit($Result, [int]$Want) {
    Assert-True ($Result.Code -eq $Want) "exit $($Result.Code), want $Want; report:`n$($Result.Report)"
}
function Assert-NoMutation {
    foreach ($sub in 'fetch', 'update-ref', 'switch', 'merge') { Assert-True (@(GitCalls $sub).Count -eq 0) "git $sub ran" }
}

# Every case starts from the same caller state and must leave it unchanged, failures included.
$callerEnv = [ordered]@{
    GOOS = 'linux'; CGO_ENABLED = '1'; GOFLAGS = '-mod=vendor'; GOPROXY = 'https://proxy.invalid'
    GOTOOLCHAIN = 'auto'; GONOPROXY = 'example.com/*'; GOWORK = $null; GOENV = $null; GIT_DIR = 'C:\elsewhere\.git'
    GIT_TERMINAL_PROMPT = $null; GIT_NO_LAZY_FETCH = $null
}
# Same rule as the script's Set-Env: $null means unset, never a present empty variable.
function Set-TestEnv([System.Collections.IDictionary]$Vars) {
    foreach ($n in $Vars.Keys) {
        if ($null -ne $Vars[$n]) { Set-Item -LiteralPath "Env:$n" -Value $Vars[$n] }
        elseif (Test-Path -LiteralPath "Env:$n") { Remove-Item -LiteralPath "Env:$n" }
    }
}
function Test-Case([string]$Name, [scriptblock]$Body) {
    Reset-Mock
    $fsMock.Root = $root
    Set-Location -LiteralPath $callerDir
    Set-TestEnv $callerEnv
    $global:LASTEXITCODE = 0
    try {
        & $Body
        Assert-True ((Get-Location).ProviderPath -eq $callerDir) "location not restored: $((Get-Location).ProviderPath)"
        foreach ($n in $callerEnv.Keys) {
            if ($null -eq $callerEnv[$n]) {
                Assert-True (-not (Test-Path -LiteralPath "Env:$n")) "$n left set: '$([Environment]::GetEnvironmentVariable($n))'"
            }
            else {
                $v = [Environment]::GetEnvironmentVariable($n)
                Assert-True ($v -ceq $callerEnv[$n]) "$n not restored: '$v'"
            }
        }
        foreach ($o in $fsMock.Build) { Assert-True (-not (Test-Path -LiteralPath (Split-Path -Parent $o))) "build folder left: $o" }
        Write-Host "ok   $Name"
    }
    catch {
        $script:failures++
        Write-Host "FAIL $Name`n     $_"
    }
}

$startLocation = Get-Location
$savedEnv = @{}
foreach ($n in $callerEnv.Keys) { $savedEnv[$n] = [Environment]::GetEnvironmentVariable($n) }
try {
    New-Item -ItemType Directory -Path (Split-Path -Parent $syncScript) -Force | Out-Null
    New-Item -ItemType Directory -Path $callerDir -Force | Out-Null
    Copy-Item -LiteralPath $source -Destination $syncScript
    Set-Content -LiteralPath (Join-Path $root 'go.mod') -Value 'module github.com/nathabonfim59/fazai'
    Set-Content -LiteralPath (Join-Path $root 'scripts\windows\build.ps1') -Value @'
param([string]$Out, [switch]$Check)
$fsMock.Build.Add($Out)
if (-not $Check) { throw 'build.ps1 called without -Check' }
if ($fsMock.BuildFail) { throw 'stub build failed' }
# Held open past the script's cleanup: Windows then refuses to delete the build folder.
if ($fsMock.LockBuildDir) { $fsMock.Lock = [IO.File]::Open((Join-Path (Split-Path -Parent $Out) 'held'), 'Create') }
exit $fsMock.BuildExit
'@

    Test-Case 'default report reads only, offline, and classifies every change' {
        $r = Invoke-Sync
        Assert-Exit $r 0
        Assert-NoMutation
        Assert-True (@(GoCalls 'vet').Count + @(GoCalls 'test').Count + $fsMock.Build.Count + $fsMock.Docker.Count -eq 0) 'checks ran without -Verify'
        Assert-True (@($fsMock.Git | Where-Object { $_.Lazy -ne '1' }).Count -eq 0) 'git ran with lazy fetch allowed'
        $lists = @(GoCalls 'list')
        Assert-True ($lists.Count -eq 2) "expected two listings, got $($lists.Count)"
        foreach ($l in $lists) {
            Assert-True ($l.Toolchain -eq 'local' -and $l.Proxy -eq 'off' -and $l.NoProxy -eq 'none' -and $l.Work -eq 'off' -and $l.GoEnv -eq 'off') "go env not pinned: $($l | Out-String)"
            Assert-True ($null -eq $l.Flags) "caller GOFLAGS leaked: $($l.Flags)"
            Assert-True ($l.Location -eq $root) "listed in $($l.Location)"
        }
        Assert-True (@($lists | Where-Object { $_.Goos -eq 'windows' -and $_.Cgo -eq '0' }).Count -eq 1) 'no windows listing with CGO_ENABLED=0'
        Assert-True (@($lists | Where-Object { $_.Goos -eq 'linux' -and $_.Cgo -eq '1' }).Count -eq 1) 'no linux listing with CGO_ENABLED=1'
        foreach ($want in '### shared (2)', '- internal/sp ace/b.go', '- internal/ui/gtk.go -> review internal/ui/winhud/',
            '### windows-only (1)', '### other build tag (1)', '### not go (1)', '### deleted (1)', '- internal/old.go',
            '### not in this checkout (unclassified) (2)', '- internal/new/up.go', 'Classified by this checkout', '## 2 new commit(s)') {
            Assert-True ($r.Report.Contains($want)) "report lacks '$want':`n$($r.Report)"
        }
        Assert-True (-not $r.Report.Contains("`e") -and -not $r.Report.Contains("`u{202E}")) 'control or bidi characters from upstream reached the report'
        Assert-True ($r.Report.Contains('- internal/evil?[2J?og.go')) 'sanitized upstream name missing'
    }

    Test-Case 'an up-to-date branch gives a short report and lists nothing' {
        $fsMock.Log = @()
        $fsMock.Diff = @()
        $r = Invoke-Sync
        Assert-Exit $r 0
        Assert-True ($r.Report.Contains('No new commits.') -and -not $r.Report.Contains('## Changed files')) $r.Report
        Assert-True (@(GoCalls 'list').Count -eq 0) 'listed packages for no changes'
    }

    Test-Case 'an existing report is never overwritten and nothing runs' {
        $p = Join-Path $callerDir 'taken.md'
        Set-Content -LiteralPath $p -Value 'mine'
        $r = Invoke-Sync @{ Report = 'taken.md' }
        Assert-True ($r.Code -eq 1) "exit $($r.Code)"
        Assert-True ((Get-Content -LiteralPath $p -Raw).Trim() -eq 'mine') 'report overwritten'
        Assert-True ($fsMock.Git.Count -eq 0) 'git ran'
    }

    Test-Case 'a report in a missing folder is refused' {
        $r = Invoke-Sync @{ Report = 'no such dir\r.md' }
        Assert-True ($r.Code -eq 1 -and $fsMock.Git.Count -eq 0) "exit $($r.Code), git calls $($fsMock.Git.Count)"
    }

    $unsafe = [ordered]@{
        'option as remote'     = @{ Upstream = '--upload-pack=evil' }
        'remote with ;'        = @{ Upstream = 'origin;calc' }
        'option as branch'     = @{ UpstreamBranch = '-main' }
        'HEAD as branch'       = @{ UpstreamBranch = 'HEAD' }
        'branch with space'    = @{ UpstreamBranch = 'ma in' }
        'option in range'      = @{ Range = '--output=x..HEAD' }
        'symmetric range'      = @{ Range = 'a...b' }
        'three-part range'     = @{ Range = 'a..b..c' }
        'reflog in range'      = @{ Range = 'HEAD@{1}..HEAD' }
        'path in range'        = @{ Range = 'HEAD:go.mod..HEAD' }
        'range with -Merge'    = @{ Range = 'v1..HEAD'; Merge = $true }
        'a registry report'    = @{ Report = 'HKCU:\Software\r.md' }
        'a blank report'       = @{ Report = ' ' }
    }
    foreach ($case in $unsafe.GetEnumerator()) {
        $params = $case.Value
        Test-Case "$($case.Key) is refused before any git call" {
            $r = Invoke-Sync $params.Clone()
            Assert-Exit $r 1
            Assert-True ($fsMock.Git.Count -eq 0) 'git ran'
        }
    }

    Test-Case 'an unknown remote is refused before fetching' {
        $r = Invoke-Sync @{ Upstream = 'nope'; Fetch = $true }
        Assert-Exit $r 1
        Assert-NoMutation
    }

    Test-Case 'a missing upstream ref says to fetch' {
        $fsMock.Refs.Remove('refs/remotes/origin/main')
        $r = Invoke-Sync
        Assert-Exit $r 1
        Assert-True ($r.Report.Contains('run with -Fetch first')) $r.Report
    }

    Test-Case '-Fetch pins the advertised commit and fast-forwards only the named ref' {
        $r = Invoke-Sync @{ Fetch = $true }
        Assert-Exit $r 0
        $f = @(GitCalls 'fetch')
        Assert-True ($f.Count -eq 1) "fetch calls: $($f.Count)"
        $a = $f[0].Args
        Assert-True ($a[-2] -eq 'origin' -and $a[-1] -eq $syncFetchedOid) "fetch args: $($a -join ' ')"
        foreach ($want in '--refmap=', '--no-prune', '--no-tags', '--no-write-fetch-head') {
            Assert-True ($a -contains $want) "fetch lacks $want`: $($a -join ' ')"
        }
        Assert-True (-not $fsMock.Rewritten) 'the configured refspec rewrote the tracking ref'
        $u = @(GitCalls 'update-ref')
        Assert-True ($u.Count -eq 1 -and $u[0].Args -contains '--no-deref') "update-ref: $(@($u | ForEach-Object { $_.Args -join ' ' }) -join '; ')"
        Assert-True ($fsMock.Refs['refs/remotes/origin/main'] -eq $syncFetchedOid) "tracking ref: $($fsMock.Refs['refs/remotes/origin/main'])"
        $sym = @(GitCalls 'symbolic-ref' | Where-Object { $_.Args[-1] -eq 'refs/remotes/origin/main' })
        Assert-True ($sym.Count -eq 1) 'tracking ref not checked for a symbolic ref'
    }

    Test-Case '-Fetch of a new branch requires the tracking ref to be absent' {
        $fsMock.LsRemote = @("$syncFetchedOid`trefs/heads/feature/x")
        $r = Invoke-Sync @{ Fetch = $true; Upstream = 'fork'; UpstreamBranch = 'feature/x' }
        Assert-Exit $r 0
        $u = @(GitCalls 'update-ref')[0].Args
        Assert-True ($u[-3] -eq 'refs/remotes/fork/feature/x' -and $u[-1] -eq ('0' * 40)) "update-ref: $($u -join ' ')"
        Assert-True (@(GitCalls 'merge-base' | Where-Object { $_.Args[1] -eq '--is-ancestor' }).Count -eq 0) 'ancestry checked without an old ref'
    }

    Test-Case '-Fetch refuses a rewritten upstream and keeps the old ref' {
        $fsMock.AncestorExit = 1
        $r = Invoke-Sync @{ Fetch = $true }
        Assert-Exit $r 1
        Assert-True (@(GitCalls 'update-ref').Count -eq 0 -and $fsMock.Refs['refs/remotes/origin/main'] -eq $syncUpstreamOid) 'tracking ref moved'
        Assert-True ($r.Report.Contains('rewritten upstream')) $r.Report
    }

    Test-Case '-Fetch refuses a symbolic tracking ref before any network access' {
        $fsMock.Symrefs = @('refs/remotes/origin/main')
        Assert-Exit (Invoke-Sync @{ Fetch = $true }) 1
        Assert-True (@(GitCalls 'ls-remote').Count -eq 0) 'asked the remote anyway'
        Assert-NoMutation
    }

    $badLs = [ordered]@{
        'no line'       = @()
        'two lines'     = @("$syncFetchedOid`trefs/heads/main", "$syncRewrittenOid`trefs/heads/main")
        'another ref'   = @("$syncFetchedOid`trefs/heads/mainx")
        'a short ID'    = @("abc123`trefs/heads/main")
    }
    foreach ($case in $badLs.GetEnumerator()) {
        $lines = $case.Value
        Test-Case "-Fetch refuses a remote answer with $($case.Key)" {
            $fsMock.LsRemote = $lines
            Assert-Exit (Invoke-Sync @{ Fetch = $true }) 1
            Assert-NoMutation
        }
    }

    Test-Case 'a failing fetch stops the run' {
        $fsMock.FetchExit = 128
        Assert-Exit (Invoke-Sync @{ Fetch = $true }) 1
        Assert-True (@(GitCalls 'log').Count -eq 0 -and @(GitCalls 'update-ref').Count -eq 0) 'continued after the failed fetch'
    }

    Test-Case '-Range classifies resolved commits offline, with no remote at all' {
        $fsMock.Refs.Remove('refs/remotes/origin/main')
        $fsMock.Remotes = @()
        $r = Invoke-Sync @{ Range = 'v1..HEAD' }
        Assert-Exit $r 0
        Assert-NoMutation
        Assert-True (@(GitCalls 'rev-parse' | Where-Object { $_.Args[-1] -eq 'v1^{commit}' -and $_.Args -contains '--end-of-options' }).Count -eq 1) 'v1 not resolved with --end-of-options'
        $log = @(GitCalls 'log')[0].Args
        Assert-True ($log[-1] -eq "$syncBaseOid..$syncHeadOid") "log range: $($log[-1])"
    }

    Test-Case 'a missing -Range revision fails' {
        Assert-Exit (Invoke-Sync @{ Range = 'v9..HEAD' }) 1
    }

    Test-Case 'an odd git diff field count fails instead of guessing' {
        $fsMock.Diff = @("M`0a.go`0D`0")
        Assert-Exit (Invoke-Sync) 1
    }

    $refusals = [ordered]@{
        'a detached HEAD'            = { $fsMock.Branch = $null }
        'a dirty tree'               = { $fsMock.Status = @("?? new file.txt`0") }
        'a merge in progress'        = { $fsMock.Refs['MERGE_HEAD'] = $syncUpstreamOid }
        'an existing sync branch'    = { $fsMock.ShowRefExit = 0 }
    }
    foreach ($case in $refusals.GetEnumerator()) {
        $setup = $case.Value
        Test-Case "-Merge refuses $($case.Key)" {
            & $setup
            Assert-Exit (Invoke-Sync @{ Merge = $true }) 1
            Assert-True (@(GitCalls 'switch').Count + @(GitCalls 'merge').Count -eq 0) 'switched or merged anyway'
        }
    }

    Test-Case '-Merge merges the pinned SHA into a new branch and asks for -Verify' {
        $r = Invoke-Sync @{ Merge = $true }
        Assert-Exit $r 0
        $s = @(GitCalls 'switch')[0].Args
        Assert-True ($s -contains "sync/upstream-$($syncUpstreamOid.Substring(0, 12))" -and $s[-1] -eq $syncHeadOid) "switch args: $($s -join ' ')"
        $m = @(GitCalls 'merge')[0].Args
        Assert-True ($m[-1] -eq $syncUpstreamOid -and $m -contains '--no-ff') "merge args: $($m -join ' ')"
        Assert-True ($r.Report.Contains('Merged into new branch') -and $r.Report.Contains('with -Verify')) $r.Report
        Assert-True (-not $r.Report.Contains('Classified by this checkout')) 'merged tree marked as uncertain'
        Assert-True (@(GoCalls 'vet').Count -eq 0) 'checks ran without -Verify'
    }

    Test-Case '-Merge with nothing new creates no branch' {
        $fsMock.Log = @()
        Assert-Exit (Invoke-Sync @{ Merge = $true }) 0
        Assert-True (@(GitCalls 'switch').Count -eq 0) 'switched anyway'
    }

    Test-Case 'a conflict exits 2, lists files and runs nothing else' {
        $fsMock.MergeExit = 1
        $fsMock.Unmerged = @("internal/ui/gtk.go`0")
        $r = Invoke-Sync @{ Merge = $true; Verify = $true }
        Assert-Exit $r 2
        Assert-True ($r.Report.Contains('## Merge conflicts') -and $r.Report.Contains('- internal/ui/gtk.go')) $r.Report
        Assert-True (@(GoCalls 'list').Count + @(GoCalls 'vet').Count -eq 0) 'went on after the conflict'
    }

    Test-Case 'a merge failure without conflicts exits 1' {
        $fsMock.MergeExit = 128
        Assert-Exit (Invoke-Sync @{ Merge = $true }) 1
    }

    Test-Case '-Verify runs every check with the caller proxy and a private build folder' {
        $r = Invoke-Sync @{ Verify = $true }
        Assert-Exit $r 0
        foreach ($c in @(GoCalls 'vet') + @(GoCalls 'test')) {
            Assert-True ($c.Toolchain -eq 'local' -and $c.Proxy -eq $callerEnv.GOPROXY) "check env: $($c | Out-String)"
        }
        $linuxVet = @(GoCalls 'vet' | Where-Object { $_.Goos -eq 'linux' })
        Assert-True ($linuxVet.Count -eq 1 -and ($linuxVet[0].Args -join ' ') -eq 'vet fazai/internal/shared') "linux vet: $(@($linuxVet | ForEach-Object { $_.Args -join ' ' }) -join '; ')"
        Assert-True ($fsMock.Build.Count -eq 1 -and $fsMock.Build[0].StartsWith([IO.Path]::GetTempPath())) "build out: $($fsMock.Build)"
    }

    $checkFailures = [ordered]@{
        'gofmt listing files'      = { $fsMock.Gofmt = @('internal\x.go') }
        'gofmt failing'            = { $fsMock.GofmtExit = 2 }
        'go test failing'          = { $fsMock.TestExit = 1 }
        'the release build throwing' = { $fsMock.BuildFail = $true }
        'the release build exiting 1' = { $fsMock.BuildExit = 1 }
        'no linux packages to vet' = { $fsMock.Pure = @('') }
    }
    foreach ($case in $checkFailures.GetEnumerator()) {
        $setup = $case.Value
        Test-Case "-Verify fails on $($case.Key) and still runs the other checks" {
            & $setup
            $r = Invoke-Sync @{ Verify = $true }
            Assert-Exit $r 1
            Assert-True ($r.Report.Contains('FAILED')) $r.Report
            Assert-True ($fsMock.Build.Count -eq 1) 'later checks skipped'
        }
    }

    Test-Case '-Linux without the image fails instead of skipping' {
        $fsMock.ImageExit = 1
        $r = Invoke-Sync @{ Linux = $true }
        Assert-Exit $r 1
        Assert-True ($fsMock.Docker.Count -eq 1) 'container run attempted'
        Assert-True (@(GoCalls 'test').Count -eq 1) '-Linux did not imply -Verify'
    }

    Test-Case 'a cleanup failure still restores the caller and fails the run' {
        $fsMock.LockBuildDir = $true
        try { $r = Invoke-Sync @{ Verify = $true } }
        finally {
            if ($fsMock.ContainsKey('Lock')) { $fsMock.Lock.Dispose() }
            # Only the script's own fazai-sync-<guid> folder directly in the temp folder, only the
            # file the stub held, and the folder only if that left it empty: nothing recursive.
            if ($fsMock.Build.Count -eq 1) {
                $dir = Split-Path -Parent $fsMock.Build[0]
                $owned = (Split-Path -Parent $dir) -eq [IO.Path]::GetTempPath().TrimEnd('\', '/') -and
                (Split-Path -Leaf $dir) -cmatch '^fazai-sync-[0-9a-f]{32}\z'
                if ($owned -and (Test-Path -LiteralPath $dir -PathType Container)) {
                    $held = Join-Path $dir 'held'
                    if (Test-Path -LiteralPath $held -PathType Leaf) { Remove-Item -LiteralPath $held -Force }
                    Remove-Item -LiteralPath $dir
                }
            }
        }
        # Only Windows refuses to delete a folder with an open file; elsewhere the run succeeds.
        Assert-Exit $r $(if ($IsWindows) { 1 } else { 0 })
    }

    Test-Case '-Linux runs make check from a read-only mount without pulling' {
        Assert-Exit (Invoke-Sync @{ Verify = $true; Linux = $true }) 0
        $run = $fsMock.Docker[1]
        Assert-True ($run -contains "${root}:/src:ro" -and ($run -join ' ').Contains('--pull never')) "docker args: $($run -join ' ')"
    }
}
finally {
    Set-Location -LiteralPath $startLocation.ProviderPath
    Set-TestEnv $savedEnv
    if (Test-Path -LiteralPath $tmp) { Remove-Item -LiteralPath $tmp -Recurse -Force }
}

if ($failures -gt 0) {
    Write-Host "$failures case(s) failed"
    exit 1
}
Write-Host 'all sync-upstream.ps1 cases passed'
exit 0
