package health

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// privateTree is the private directory an agent check runs its CLI in: the working directory and
// the isolated homes, config and state folders live beneath root. Remove deletes all of it.
type privateTree struct {
	root   string
	mkdir  func(name string) (string, error)
	remove func() error
}

// Root is the tree's absolute root.
func (t *privateTree) Root() string { return t.root }

// Mkdir creates one new private folder directly under the root and returns its path.
func (t *privateTree) Mkdir(name string) (string, error) { return t.mkdir(name) }

// Remove deletes the tree. Its error may name the tree's path: report it through withCleanup,
// never as is.
func (t *privateTree) Remove() error {
	if t == nil || t.remove == nil {
		return nil
	}
	return t.remove()
}

// plainTree is a tree over an existing directory the caller has already made private: the Linux
// memory root, or a test fixture. Every folder it makes is checked with verifyPrivateFolder, so
// on Windows nothing (a copied login above all) is ever put in a folder others can read.
//
// root must be an absolute folder the caller has verified: Remove deletes it.
func plainTree(root string) *privateTree {
	return &privateTree{
		root: root,
		// MkdirAll as before the Windows port: the root is fresh and empty, so nothing else is there.
		mkdir: func(name string) (string, error) {
			p := filepath.Join(root, name)
			if err := os.MkdirAll(p, 0o700); err != nil {
				return "", err
			}
			if err := verifyPrivateFolder(p); err != nil {
				return "", err
			}
			return p, nil
		},
		remove: func() error { return os.RemoveAll(root) },
	}
}

// Refusals of an injected folder. Nothing is changed or removed in a refused folder.
var (
	errInjectedNotAbs   = errors.New("injected private folder must be an absolute path")
	errInjectedNotEmpty = errors.New("injected private folder is not empty")
)

// injectedTree makes a tree in the directory mk creates. Injected fixtures may live on disk
// (t.TempDir). The folder must be absolute, private (verifyPrivateFolder: on Windows the seam
// can't point a check, or the Codex login copy, at a folder with broad inherited ACLs) and empty,
// all checked before anything in it is changed; only then is it narrowed (chmodPrivate) and owned
// by the tree, whose Remove deletes it. Production never sets mk.
func injectedTree(mk func(dir, pattern string) (string, error)) (*privateTree, error) {
	dir, err := mk("", "fazai-health-")
	if err != nil {
		return nil, err
	}
	if dir == "" || !filepath.IsAbs(dir) {
		return nil, errInjectedNotAbs
	}
	dir = filepath.Clean(dir)
	if err := verifyPrivateFolder(dir); err != nil {
		return nil, err
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	if len(ents) > 0 {
		return nil, errInjectedNotEmpty
	}
	if err := chmodPrivate(dir); err != nil {
		return nil, err
	}
	return plainTree(dir), nil
}

// preparePrivateDir makes the private tree for an agent check: mk's directory when a test
// injects one, otherwise the platform's verified private root (defaultPrivateTree).
func preparePrivateDir(env []string, mk func(dir, pattern string) (string, error)) (*privateTree, error) {
	if mk != nil {
		return injectedTree(mk)
	}
	return defaultPrivateTree(env)
}

// cleanupStep is one cleanup that failed: what was being done, why it failed, and what the user
// can do about it ("" for the generic advice).
type cleanupStep struct {
	what string
	err  error
	fix  string
}

const cleanupFix = "Check again; if it keeps happening, restart your session."

// withCleanup folds failed cleanups into the check's result: a working check fails, and a failed
// one keeps its summary and fix and lists the cleanups in its detail. Every failed step is
// reported, each by class (cleanupDetail), never with a path or login data.
func withCleanup(r Result, label string, steps ...cleanupStep) Result {
	var parts []string
	fix := ""
	for _, s := range steps {
		if s.err == nil {
			continue
		}
		parts = append(parts, s.what+": "+cleanupDetail(s.err))
		if fix == "" && s.fix != "" {
			fix = s.fix
		}
	}
	if len(parts) == 0 {
		return r
	}
	detail := "cleanup: " + strings.Join(parts, "; ")
	if r.Status != Failed {
		if fix == "" {
			fix = cleanupFix
		}
		return agentResult(label, Failed, "Couldn't clean up after the "+label+" check", fix, detail)
	}
	if r.Detail != "" {
		detail = r.Detail + "; " + detail
	}
	r.Detail = detail
	return r
}

// removeStep is the tree's removal as a cleanup step.
func removeStep(t *privateTree) cleanupStep {
	return cleanupStep{what: "remove the private folder", err: t.Remove()}
}
