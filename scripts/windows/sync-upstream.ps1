#!/usr/bin/env pwsh
#Requires -Version 7.0
# Says what upstream (Linux) changed and, on request, merges it into a Windows branch.
# Needs PowerShell 7 or later (pwsh).
#
#   pwsh scripts/windows/sync-upstream.ps1                      # offline report, changes nothing
#   pwsh scripts/windows/sync-upstream.ps1 -Fetch               # fetch upstream first, then report
#   pwsh scripts/windows/sync-upstream.ps1 -Range a1b2c3..d4e5f6
#   pwsh scripts/windows/sync-upstream.ps1 -Merge -Verify -Linux -Report sync.md
#
# The default only reads: the existing refs/remotes/<Upstream>/<UpstreamBranch>, no fetch, no
# checks, and the checkout, index and refs stay as they were. Each explicit option adds one effect:
#   -Fetch   asks the remote for that one branch's commit, fetches exactly that commit (no tags,
#            no submodules, no configured refspecs, no pruning, no FETCH_HEAD) into the object
#            store, and moves refs/remotes/<Upstream>/<UpstreamBranch> only when it is a
#            fast-forward of the value read before fetching. A symbolic tracking ref is refused.
#   -Merge   creates sync/upstream-<sha> from the current branch and merges upstream into it
#            (never a rebase, never a push) without running any of it. On a conflict the merge
#            is left in progress there. Merge only revisions you already trust.
#   -Verify  runs gofmt, vet, the tests and the release-build path check on this checkout: that
#            executes its code, and go may download modules (the caller's GOPROXY applies).
#   -Linux   implies -Verify and also runs `make check` in an existing fazai-ci container image,
#            which may download modules too. Docker never builds or pulls the image.
#   -Report  writes the report to a new file; an existing file is never overwritten.
# Without -Fetch, -Verify and -Linux nothing touches the network.
# Exit codes: 0 ok, 1 error or failed check, 2 merge conflict.
#
# Changed Go files are classified by asking the toolchain which platforms compile them in this
# checkout. Upstream can change a file's build constraints, so the report says when the checkout
# is not the revision it classifies (it is after -Merge), and marks files the checkout lacks.
#
# From PR #3 (5273379).
[CmdletBinding()]
param(
    [Alias('Remote')][string]$Upstream = 'origin',
    [Alias('Branch')][string]$UpstreamBranch = 'main',
    [switch]$Fetch,
    [switch]$Merge,
    [switch]$Verify,
    [switch]$Linux,
    [string]$Report,
    # Classify the files of this revision range instead (e.g. to review an older sync): a..b
    [string]$Range
)
Set-StrictMode -Version 3.0
$ErrorActionPreference = 'Stop'
$PSNativeCommandUseErrorActionPreference = $false

$namePattern = '^[A-Za-z0-9][A-Za-z0-9._-]{0,63}\z'
$branchPattern = '^[A-Za-z0-9][A-Za-z0-9._/-]{0,127}\z'
$revPattern = '^[A-Za-z0-9][A-Za-z0-9._/~^-]{0,127}\z'
$shaPattern = '^[0-9a-f]{40}([0-9a-f]{24})?\z'

# Where the Windows side of each Linux-only area lives. A hint for the review, not a rule; the
# first matching prefix wins.
$counterparts = [ordered]@{
    'internal/desktop/wayland/' = 'internal/desktop/win32/'
    'internal/desktop/niri/'    = 'internal/desktop/win32/'
    'internal/desktop/atspi/'   = 'internal/desktop/uia/'
    'internal/takeover/'        = 'internal/takeover/*_windows.go'
    'internal/ui/tray'          = 'internal/ui/winhud/tray_*'
    'internal/ui/'              = 'internal/ui/winhud/'
    'internal/tools/'           = 'internal/tools/*_windows.go'
    'internal/agent/'           = 'internal/agent/*_windows.go'
    'internal/hexapi/'          = 'internal/hexapi/*_windows.go'
    'internal/ipc/'             = 'internal/ipc/*_windows.go'
    'internal/config/'          = 'internal/config/*_windows.go'
    'cmd/fazai/'                = 'cmd/fazai/*_windows.go'
}

# Pinned for every go and git call: no toolchain download, no module proxy and no direct module
# fetch (GONOPROXY=none, or GOPRIVATE would bypass GOPROXY=off), no go.work, no go env file or
# GOFLAGS from the caller, no git prompt, no lazy fetch in a partial clone, and git works on this
# checkout whatever GIT_DIR says. -Verify gives the module download settings back (Invoke-Checks).
$pinnedEnv = [ordered]@{
    GOTOOLCHAIN = 'local'; GOPROXY = 'off'; GONOPROXY = 'none'; GOWORK = 'off'; GOENV = 'off'; GOFLAGS = $null
    GOOS = $null; CGO_ENABLED = $null; GIT_TERMINAL_PROMPT = '0'; GIT_NO_LAZY_FETCH = '1'
    GIT_DIR = $null; GIT_WORK_TREE = $null; GIT_INDEX_FILE = $null
}
$callerEnv = @{}
foreach ($n in $pinnedEnv.Keys) { $callerEnv[$n] = [Environment]::GetEnvironmentVariable($n) }

$out = [System.Collections.Generic.List[string]]::new()
function Say([string]$s) { Write-Host $s; $out.Add($s) }

# Commit subjects and file names come from upstream: no control or bidi characters reach the
# terminal or the report. Not named Clean: that is a keyword since PowerShell 7.3.
function ConvertTo-CleanLine([string]$s) { $s -replace '[\p{Cc}\u200E\u200F\u202A-\u202E\u2066-\u2069]', '?' }

# $null removes the variable. [Environment]::SetEnvironmentVariable would get '' from PowerShell's
# string conversion and, on Windows, leave a present empty variable behind.
function Set-Env([System.Collections.IDictionary]$Vars) {
    foreach ($n in $Vars.Keys) {
        if ($null -ne $Vars[$n]) { Set-Item -LiteralPath "Env:$n" -Value $Vars[$n] }
        elseif (Test-Path -LiteralPath "Env:$n") { Remove-Item -LiteralPath "Env:$n" }
    }
}

# Runs a native command and returns its output lines; a nonzero exit throws unless allowed.
function Invoke-Native([string]$Tool, [string[]]$ToolArgs, [switch]$AllowFailure) {
    $lines = @(& $Tool @ToolArgs)
    $code = $LASTEXITCODE
    if (-not $AllowFailure -and $code -ne 0) { throw "$Tool $($ToolArgs[0]) failed (exit $code)" }
    [pscustomobject]@{ Code = $code; Lines = [string[]]@($lines | ForEach-Object { "$_" }) }
}

# Resolves a validated revision to a full commit SHA, or $null when it does not exist.
function Resolve-Commit([string]$Rev) {
    $r = Invoke-Native git @('rev-parse', '--verify', '--quiet', '--end-of-options', "$Rev^{commit}") -AllowFailure
    if ($r.Code -ne 0 -or $r.Lines.Count -ne 1 -or $r.Lines[0] -cnotmatch $shaPattern) { return $null }
    return $r.Lines[0]
}

# git -z output split into its NUL-separated fields.
function Split-Nul([string[]]$Lines) { @(($Lines -join "`n") -split "`0" | Where-Object { $_ -ne '' }) }

# Repo-relative paths, with forward slashes, of the Go files the toolchain compiles for one GOOS.
function Get-CompiledFiles([string]$Goos, [string]$Cgo) {
    Set-Env @{ GOOS = $Goos; CGO_ENABLED = $Cgo }
    try {
        $tmpl = '{{range .GoFiles}}{{$.Dir}}|{{.}}{{println}}{{end}}{{range .CgoFiles}}{{$.Dir}}|{{.}}{{println}}{{end}}' +
        '{{range .TestGoFiles}}{{$.Dir}}|{{.}}{{println}}{{end}}{{range .XTestGoFiles}}{{$.Dir}}|{{.}}{{println}}{{end}}'
        $r = Invoke-Native go @('list', '-e', '-f', $tmpl, './...')
    }
    finally { Set-Env @{ GOOS = $null; CGO_ENABLED = $null } }
    $set = [System.Collections.Generic.HashSet[string]]::new([StringComparer]::OrdinalIgnoreCase)
    foreach ($l in $r.Lines) {
        if (-not $l) { continue }
        $dir, $file = $l -split '\|', 2
        [void]$set.Add([IO.Path]::GetRelativePath($root, (Join-Path $dir $file)).Replace('\', '/'))
    }
    if ($set.Count -eq 0) { throw "go list found no files for $Goos" }
    return , $set
}

function Invoke-Checks {
    Say ''
    Say '## Checks'
    function Check([string]$Name, [scriptblock]$Body) {
        $ok = $false
        try { $ok = [bool](& $Body) } catch { Write-Host "  $Name`: $_" }
        Say ("- {0}: {1}" -f $Name, $(if ($ok) { 'ok' } else { 'FAILED' }))
        if (-not $ok) { $script:checkFailures++ }
    }
    # The tests may need modules this checkout has not downloaded yet: the caller's proxy settings.
    Set-Env @{ GOPROXY = $callerEnv.GOPROXY; GONOPROXY = $callerEnv.GONOPROXY; GOENV = $callerEnv.GOENV; GOOS = 'windows'; CGO_ENABLED = '0' }
    try {
        Check 'gofmt' { $r = Invoke-Native gofmt @('-l', 'cmd', 'internal') -AllowFailure; $r.Lines | Out-Host; $r.Code -eq 0 -and $r.Lines.Count -eq 0 }
        Check 'go vet (windows)' { & go vet ./... | Out-Host; $LASTEXITCODE -eq 0 }
        Check 'go test (windows)' { & go test -count=1 ./... | Out-Host; $LASTEXITCODE -eq 0 }
        # Linux packages that need cgo (GTK) cannot be vetted from here; the rest can.
        Check 'go vet (linux, packages without cgo)' {
            Set-Env @{ GOOS = 'linux'; CGO_ENABLED = '1' }
            $r = Invoke-Native go @('list', '-e', '-f', '{{if not .CgoFiles}}{{.ImportPath}}{{range .Deps}} {{.}}{{end}}{{println}}{{end}}', './...')
            $pure = @($r.Lines | Where-Object { $_ -and $_ -notmatch 'gotk4|internal/ui/layershell' } | ForEach-Object { ($_ -split ' ')[0] })
            Set-Env @{ CGO_ENABLED = '0' }
            if ($pure.Count -eq 0) { throw 'no packages to vet' }
            & go vet @pure | Out-Host
            $LASTEXITCODE -eq 0
        }
        Set-Env @{ GOOS = $null; CGO_ENABLED = $null }
        Check 'release build has no local paths' {
            $global:LASTEXITCODE = -1
            & (Join-Path $PSScriptRoot 'build.ps1') -Check -Out (Join-Path $script:work 'fazai.exe') | Out-Host
            $LASTEXITCODE -eq 0
        }
        if ($Linux) {
            Check 'make check (linux container, fazai-ci:latest)' {
                $img = Invoke-Native docker @('image', 'inspect', '--format', '{{.Id}}', 'fazai-ci:latest') -AllowFailure
                if ($img.Code -ne 0) { throw 'no fazai-ci:latest image; build it once with `bash scripts/ci.sh true` from WSL' }
                # The checkout is mounted read-only and copied inside; only the fz-go cache volume is written.
                & docker run --rm --pull never -v "${root}:/src:ro" -v fz-go:/fz-go --user 1000:1000 -e HOME=/tmp `
                    fazai-ci:latest bash -c 'cp -a /src /tmp/w && cd /tmp/w && make check' | Out-Host
                $LASTEXITCODE -eq 0
            }
        }
    }
    finally { Set-Env @{ GOPROXY = 'off'; GONOPROXY = 'none'; GOENV = 'off'; GOOS = $null; CGO_ENABLED = $null } }
}

$exitCode = 1
$checkFailures = 0
$work = $null
$reportPath = $null
$pushed = $false
$conflicted = $false
$root = (Resolve-Path -LiteralPath (Join-Path $PSScriptRoot '..\..')).ProviderPath
try {
    Set-Env $pinnedEnv
    # Arguments first, before any git call: nothing here may reach git as an option.
    if ($Upstream -cnotmatch $namePattern) { throw "-Upstream is not a plain remote name: $(ConvertTo-CleanLine $Upstream)" }
    if ($UpstreamBranch -cnotmatch $branchPattern -or $UpstreamBranch -ceq 'HEAD') { throw "-UpstreamBranch is not a plain branch name: $(ConvertTo-CleanLine $UpstreamBranch)" }
    if ($Range) {
        $ends = $Range -split '\.\.'
        if ($ends.Count -ne 2 -or $ends[0] -cnotmatch $revPattern -or $ends[1] -cnotmatch $revPattern) {
            throw "-Range must be a..b with plain revisions: $(ConvertTo-CleanLine $Range)"
        }
        if ($Merge) { throw '-Range only classifies; it cannot be combined with -Merge' }
    }
    if ($Linux) { $Verify = [switch]$true }
    if ($PSBoundParameters.ContainsKey('Report')) {
        if ([string]::IsNullOrWhiteSpace($Report)) { throw '-Report must name a file' }
        $provider = $null; $drive = $null
        # Relative to the caller's location, like any other command's path argument.
        $p = $ExecutionContext.SessionState.Path.GetUnresolvedProviderPathFromPSPath($Report, [ref]$provider, [ref]$drive)
        if ($provider.Name -ne 'FileSystem') { throw "-Report must be a file system path: $(ConvertTo-CleanLine $Report)" }
        if (Test-Path -LiteralPath $p) { throw "-Report already exists, not overwriting: $(ConvertTo-CleanLine $p)" }
        if (-not (Test-Path -LiteralPath (Split-Path -Parent $p) -PathType Container)) { throw "-Report folder does not exist: $(ConvertTo-CleanLine $p)" }
        $reportPath = $p # from here on, even a failure is reported
    }
    # A private stack name: Pop-Location below can only undo our own Push-Location.
    Push-Location -LiteralPath $root -StackName fazai-sync
    $pushed = $true
    Invoke-Native git @('check-ref-format', '--branch', $UpstreamBranch) | Out-Null
    # -Range alone needs no remote at all, so it works offline in any clone.
    if ((-not $Range -or $Fetch) -and (Invoke-Native git @('remote')).Lines -cnotcontains $Upstream) {
        throw "no git remote named $Upstream"
    }

    if ($Merge) {
        if (-not (Test-Path -LiteralPath (Join-Path $root 'go.mod') -PathType Leaf)) { throw "not a fazai checkout (no go.mod): $root" }
        $sym = Invoke-Native git @('symbolic-ref', '--quiet', '--short', 'HEAD') -AllowFailure
        if ($sym.Code -ne 0) { throw '-Merge needs a branch checked out, not a detached HEAD' }
        foreach ($state in 'MERGE_HEAD', 'CHERRY_PICK_HEAD', 'REVERT_HEAD') {
            if (Resolve-Commit $state) { throw "a $state is in progress; finish or abort it first" }
        }
        if ((Invoke-Native git @('status', '--porcelain', '--untracked-files=normal', '-z')).Lines -join '') {
            throw 'the working tree has uncommitted or untracked changes; commit or stash them first'
        }
    }
    if ($Fetch) {
        $tracking = "refs/remotes/$Upstream/$UpstreamBranch"
        # Only the ref named here moves, never what a symbolic ref (such as origin/HEAD) points at.
        if ((Invoke-Native git @('symbolic-ref', '--quiet', $tracking) -AllowFailure).Code -eq 0) {
            throw "$tracking is a symbolic ref; not updating it"
        }
        # Read before any network access: the fast-forward check and the swap compare with this.
        $old = Resolve-Commit $tracking
        $ls = (Invoke-Native git @('ls-remote', '--refs', '--', $Upstream, "refs/heads/$UpstreamBranch")).Lines
        $m = [regex]::Match(($ls -join "`n"), '^(?<sha>[0-9a-f]{40}(?:[0-9a-f]{24})?)\t' + [regex]::Escape("refs/heads/$UpstreamBranch") + '\z')
        if ($ls.Count -ne 1 -or -not $m.Success) { throw "the remote did not name exactly one commit for $UpstreamBranch" }
        $new = $m.Groups['sha'].Value
        # That commit by ID, with an empty --refmap so remote.<name>.fetch updates no ref, nothing
        # pruned and no FETCH_HEAD: the only ref change is the update-ref below.
        Invoke-Native git @('fetch', '--quiet', '--no-tags', '--no-recurse-submodules', '--no-prune', '--no-write-fetch-head',
            '--refmap=', '--', $Upstream, $new) | Out-Null
        if ((Resolve-Commit $new) -ne $new) { throw "git fetch did not bring $($new.Substring(0, 12))" }
        if ($old) {
            $ff = Invoke-Native git @('merge-base', '--is-ancestor', $old, $new) -AllowFailure
            if ($ff.Code -eq 1) { throw "$Upstream/$UpstreamBranch was rewritten upstream; $tracking left at $($old.Substring(0, 12))" }
            if ($ff.Code -ne 0) { throw "git merge-base failed (exit $($ff.Code))" }
        }
        # A null old value means the ref must not exist yet.
        $expect = if ($old) { $old } else { '0' * $new.Length }
        Invoke-Native git @('update-ref', '--no-deref', '-m', 'sync-upstream: fast-forward', '--', $tracking, $new, $expect) | Out-Null
    }

    $head = Resolve-Commit 'HEAD'
    if (-not $head) { throw 'HEAD is not a commit' }
    if ($Range) {
        $base = Resolve-Commit $ends[0]
        $target = Resolve-Commit $ends[1]
        if (-not $base -or -not $target) { throw "a revision of -Range does not exist: $(ConvertTo-CleanLine $Range)" }
        $label = ConvertTo-CleanLine $Range
        Say "# Classifying $label"
    }
    else {
        $label = "$Upstream/$UpstreamBranch"
        $target = Resolve-Commit "refs/remotes/$label"
        if (-not $target) { throw "refs/remotes/$label does not exist; run with -Fetch first" }
        $here = (Invoke-Native git @('rev-parse', '--abbrev-ref', 'HEAD')).Lines[0]
        $base = (Invoke-Native git @('merge-base', $head, $target)).Lines[0]
        if ($base -cnotmatch $shaPattern) { throw "no common ancestor of HEAD and $label" }
        Say "# Upstream sync: $label ($($target.Substring(0, 12))) into $(ConvertTo-CleanLine $here)"
    }
    Say ''
    $commits = @((Invoke-Native git @('log', '--no-decorate', '--format=%h %s', "$base..$target")).Lines | ForEach-Object { ConvertTo-CleanLine $_ })
    if ($commits.Count -eq 0) { Say 'No new commits.' }
    else {
        Say "## $($commits.Count) new commit(s)"
        $commits | ForEach-Object { Say "- $_" }
    }
    $fields = @(Split-Nul (Invoke-Native git @('diff', '--name-status', '-z', '--no-renames', '--no-ext-diff', $base, $target)).Lines)
    if ($fields.Count % 2) { throw 'git diff printed an odd number of fields' }

    $merged = $false
    if ($Merge -and $commits.Count -gt 0) {
        $branch = "sync/upstream-$($target.Substring(0, 12))"
        if ((Invoke-Native git @('show-ref', '--verify', '--quiet', "refs/heads/$branch") -AllowFailure).Code -eq 0) {
            throw "branch $branch already exists; delete or rename it first"
        }
        Invoke-Native git @('switch', '--quiet', '--no-track', '-c', $branch, $head) | Out-Null
        $m = Invoke-Native git @('merge', '--no-ff', '--no-edit', '-m', "Merge $label ($($target.Substring(0, 12))) into $branch", '--', $target) -AllowFailure
        if ($m.Code -ne 0) {
            $conflicts = @(Split-Nul (Invoke-Native git @('diff', '--name-only', '--diff-filter=U', '-z')).Lines)
            if ($conflicts.Count -eq 0) { throw "git merge failed (exit $($m.Code)) on $branch; $(ConvertTo-CleanLine $here) is unchanged" }
            Say ''
            Say "## Merge conflicts on $branch"
            $conflicts | ForEach-Object { Say "- $(ConvertTo-CleanLine $_)" }
            Say "The merge is still in progress on $branch. Resolve and commit it, then run this script with -Verify."
            $conflicted = $true
        }
        else {
            if ((Resolve-Commit 'HEAD^2') -ne $target) { throw "the merge on $branch did not record $label as its second parent" }
            $merged = $true
            Say ''
            Say "Merged into new branch $branch (nothing pushed)."
        }
    }

    if (-not $conflicted -and $fields.Count -gt 0) {
        $win = Get-CompiledFiles 'windows' '0'
        $lin = Get-CompiledFiles 'linux' '1'
        # Upstream names are only compared with what git and go list, never used as paths here.
        $tracked = [System.Collections.Generic.HashSet[string]]::new([string[]]@(Split-Nul (Invoke-Native git @('ls-files', '-z', '--full-name')).Lines), [StringComparer]::Ordinal)
        $rows = for ($i = 0; $i -lt $fields.Count; $i += 2) {
            $f = $fields[$i + 1]
            $kind = if ($fields[$i] -ceq 'D') { 'deleted' }
            elseif (-not $f.EndsWith('.go')) { 'not go' }
            elseif (-not $tracked.Contains($f)) { 'not in this checkout (unclassified)' }
            elseif ($win.Contains($f) -and $lin.Contains($f)) { 'shared' }
            elseif ($lin.Contains($f)) { 'linux-only' }
            elseif ($win.Contains($f)) { 'windows-only' }
            else { 'other build tag' }
            $hint = ''
            if ($kind -eq 'linux-only') {
                foreach ($k in $counterparts.Keys) { if ($f.StartsWith($k)) { $hint = $counterparts[$k]; break } }
            }
            [pscustomobject]@{ File = (ConvertTo-CleanLine $f); Kind = $kind; Hint = $hint }
        }
        Say ''
        Say '## Changed files'
        if (-not $merged -and $head -ne $target) {
            Say "Classified by this checkout ($($head.Substring(0, 12))), not $($target.Substring(0, 12)): upstream may have changed a file's build constraints."
        }
        foreach ($g in ($rows | Group-Object Kind | Sort-Object Name)) {
            Say "### $($g.Name) ($($g.Count))"
            foreach ($r in $g.Group) {
                if ($r.Hint) { Say "- $($r.File) -> review $($r.Hint)" } else { Say "- $($r.File)" }
            }
        }
    }

    if ($Verify -and -not $conflicted) {
        # Our own new folder for the build check: nothing outside it is written or removed.
        $work = Join-Path ([IO.Path]::GetTempPath()) ('fazai-sync-' + [guid]::NewGuid().ToString('N'))
        New-Item -ItemType Directory -Path $work | Out-Null
        Invoke-Checks
    }
    elseif ($merged) {
        Say ''
        Say 'No checks ran: run this script with -Verify to check the merged code.'
    }
    $exitCode = if ($conflicted) { 2 } else { [int]($checkFailures -gt 0) }
}
catch {
    Say ''
    Say "error: $(ConvertTo-CleanLine "$_")"
    $exitCode = 1
}
finally {
    if ($reportPath) {
        try {
            $fs = [IO.File]::Open($reportPath, [IO.FileMode]::CreateNew, [IO.FileAccess]::Write)
            try { $w = [IO.StreamWriter]::new($fs, [Text.UTF8Encoding]::new($false)); $w.Write(($out -join "`n") + "`n"); $w.Flush() }
            finally { $fs.Dispose() }
            Write-Host "report: $reportPath"
        }
        catch { Write-Host "could not write the report: $_"; $exitCode = 1 }
    }
    try { if ($work -and (Test-Path -LiteralPath $work)) { Remove-Item -LiteralPath $work -Recurse -Force } }
    catch { Write-Host "could not remove $work`: $_"; $exitCode = 1 }
    Set-Env $callerEnv
    if ($pushed) { Pop-Location -StackName fazai-sync }
}
exit $exitCode
