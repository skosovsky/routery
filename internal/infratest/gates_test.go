//go:build !integration && !e2e

package infratest_test

import (
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestUnsignedBreak(t *testing.T) {
	t.Parallel()
	// Arrange.
	f := newReleaseFixture(t)
	command(
		t,
		f.repo, nil,
		"git",
		"--git-dir="+f.remote,
		"update-ref",
		"refs/tags/v0.7.3",
		strings.Fields(f.initialRefs)[0],
	)
	for _, tag := range []string{"archive/refs/tags/v0.99.0", "v0.019.0", "v0.20.0-rc1"} {
		command(
			t,
			f.repo, nil,
			"git",
			"--git-dir="+f.remote,
			"update-ref",
			"refs/tags/"+tag,
			strings.Fields(f.initialRefs)[0],
		)
	}
	before := command(t, f.repo, nil, "git", "ls-remote", "--refs", f.remote)
	if out, err := f.invoke(t, "break"); err == nil || !strings.Contains(out, "NOTICE.md") {
		t.Fatal(out)
	}
	if command(t, f.repo, nil, "git", "ls-remote", "--refs", f.remote) != before {
		t.Fatal("published without notice")
	}
	write(t, filepath.Join(f.repo, "docs/releases/v0.8.0/NOTICE.md"), []byte("# routery v0.8.0"))
	command(t, f.repo, nil, "git", "add", "docs")
	command(t, f.repo, nil, "git", "commit", "--no-gpg-sign", "-m", "notice")
	for _, key := range []string{"commit.gpgsign", "tag.gpgsign", "push.gpgsign"} {
		command(t, f.repo, nil, "git", "config", key, "true")
	}
	command(t, f.repo, nil, "git", "config", "gpg.program", "/missing/signing-program")
	// Act.
	cmd := exec.CommandContext(t.Context(), "/bin/bash", "scripts/release.sh", "break")
	cmd.Dir = f.repo
	cmd.Stdin = strings.NewReader("n\n")
	if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "candidate retained") {
		t.Fatalf("%v %s", err, out)
	}
	if command(t, f.repo, nil, "git", "ls-remote", "--refs", f.remote) != before {
		t.Fatal("published after cancellation")
	}
	if out, err := f.invoke(t, "resume"); err != nil {
		t.Fatal(out)
	}
	// Assert.
	record := filepath.Join(f.repo, ".git/library-releases/active")
	candidate := strings.TrimSpace(string(read(t, filepath.Join(record, "candidate"))))
	if candidate == command(t, f.repo, nil, "git", "rev-parse", "HEAD") ||
		strings.Contains(command(t, f.repo, nil, "git", "--git-dir="+f.remote, "cat-file", "-p", candidate), "gpgsig") {
		t.Fatal("expected unsigned new commit")
	}
	for _, tag := range []string{"v0.8.0", "packages/test/v0.8.0"} {
		if command(t, f.repo, nil, "git", "--git-dir="+f.remote, "rev-parse", "refs/tags/"+tag) != candidate {
			t.Fatal(tag)
		}
	}
	if strings.Count(string(read(t, filepath.Join(record, "gate-order"))), "test-live") != 1 {
		t.Fatal("repeated live")
	}
}

func TestPreparationFailure(t *testing.T) {
	t.Parallel()
	// Arrange.
	f := newReleaseFixture(t)
	write(
		t,
		filepath.Join(f.repo, "packages/test/adapter.go"),
		[]byte("package adapter\nimport \"example.invalid/fixture\"\nvar _ = fixture.Missing\n"),
	)
	command(t, f.repo, nil, "git", "add", ".")
	command(t, f.repo, nil, "git", "commit", "--no-gpg-sign", "-m", "broken")
	// Act.
	for _, op := range []string{"patch", "resume"} {
		if out, err := f.invoke(t, op); err == nil {
			t.Fatal(out)
		}
	}
	// Assert.
	if command(t, f.repo, nil, "git", "ls-remote", "--refs", f.remote) != f.initialRefs {
		t.Fatal("published broken graph")
	}
	if out, err := f.invoke(t, "abandon"); err != nil {
		t.Fatal(out)
	}
	write(
		t,
		filepath.Join(f.repo, "packages/test/adapter.go"),
		[]byte("package adapter\nimport _ \"example.invalid/fixture\"\n"),
	)
	command(t, f.repo, nil, "git", "add", ".")
	command(t, f.repo, nil, "git", "commit", "--no-gpg-sign", "-m", "corrected")
	if out, err := f.invoke(t, "patch"); err != nil {
		t.Fatal(out)
	}
}

func TestRejectRewrite(t *testing.T) {
	t.Parallel()
	for _, key := range []string{"insteadOf", "pushInsteadOf"} {
		t.Run(key, func(t *testing.T) {
			t.Parallel()
			// Arrange.
			f := newReleaseFixture(t)
			command(t, f.repo, nil, "git", "config", "url.ssh://invalid/."+key, f.remote)
			// Act.
			out, err := f.invoke(t, "patch")
			// Assert.
			if err == nil || !strings.Contains(out, "rewrite") {
				t.Fatal(out)
			}
			if strings.Join(
				strings.Fields(command(t, f.repo, nil, "git", "--git-dir="+f.remote, "show-ref")),
				" ",
			) != strings.Join(
				strings.Fields(f.initialRefs),
				" ",
			) {
				t.Fatal("changed refs")
			}
		})
	}
}

func TestCheckFailures(t *testing.T) {
	for _, tc := range []struct{ target, tool, body, want string }{
		{"lint", "golangci-lint", "exit 17", "Error 17"},
		{"vuln", "govulncheck", `if [ "$1" = -version ]; then echo 'Scanner: govulncheck@v1.11.0'; echo 'DB updated: 2026-12-18'; exit 0; fi
echo 'Vulnerability #1: GO-fixture'; exit 3`, "GO-fixture"},
	} {
		t.Run(tc.target, func(t *testing.T) {
			// Arrange.
			dir := t.TempDir()
			for _, file := range []string{"Makefile", "scripts/check.py", "scripts/testdata/declarations.go"} {
				write(t, filepath.Join(dir, file), read(t, filepath.Join(repoRoot(t), file)))
			}
			write(t, filepath.Join(dir, "go.mod"), []byte("module example.invalid/fixture"))
			tool := filepath.Join(dir, tc.tool)
			write(t, tool, []byte("#!/bin/sh\n"+tc.body+"\n"))
			if err := os.Chmod(tool, 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
			// Act.
			cmd := exec.CommandContext(t.Context(), "make", tc.target)
			cmd.Dir = dir
			out, err := cmd.CombinedOutput()
			// Assert.
			if err == nil || !strings.Contains(string(out), tc.want) {
				t.Fatalf("%v %s", err, out)
			}
		})
	}
}

func TestResumeEvidence(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"changed-version", "changed-proof", "missing-proof", "extra-file"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			// Arrange.
			f := newReleaseFixture(t)
			retainPatch(t, f)
			record := filepath.Join(f.repo, ".git/library-releases/active")
			switch mode {
			case "changed-version":
				command(
					t,
					f.repo, nil,
					"git",
					"--git-dir="+f.remote,
					"update-ref",
					"refs/tags/v0.1.0",
					strings.Fields(f.initialRefs)[0],
				)
			case "changed-proof":
				write(t, filepath.Join(record, "passed"), []byte("other"))
			case "missing-proof":
				if err := os.Remove(filepath.Join(record, "passed")); err != nil {
					t.Fatal(err)
				}
				write(t, filepath.Join(record, "reject-check"), []byte("fail"))
			case "extra-file":
				write(t, filepath.Join(record, "checkout/extra.go"), []byte("package fixture"))
			}
			before := command(t, f.repo, nil, "git", "ls-remote", "--refs", f.remote)
			// Act.
			out, err := f.invoke(t, "resume")
			// Assert.
			if mode == "missing-proof" && (!strings.Contains(out, "candidate failed lint") ||
				strings.Count(string(read(t, filepath.Join(record, "gate-order"))), "lint") != 2) {
				t.Fatalf("missing gate retry: %s", out)
			}
			if err == nil || command(t, f.repo, nil, "git", "ls-remote", "--refs", f.remote) != before {
				t.Fatal(out)
			}
		})
	}
}

func TestIncompleteSeal(t *testing.T) {
	t.Parallel()
	// Arrange.
	f := newReleaseFixture(t)
	cmd := exec.CommandContext(
		t.Context(),
		"/bin/bash",
		"scripts/release.sh",
		"patch",
		strings.Fields(f.initialRefs)[0],
	)
	cmd.Dir = f.repo
	cmd.Stdin = strings.NewReader("n\n")
	if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "candidate retained") {
		t.Fatal(string(out))
	}
	record := filepath.Join(f.repo, ".git/library-releases/active")
	write(t, filepath.Join(record, "phase"), []byte("preparing\n"))
	write(t, filepath.Join(record, "refs"), nil)
	if err := os.Remove(filepath.Join(record, "passed")); err != nil {
		t.Fatal(err)
	}
	// Act.
	out, err := f.invoke(t, "inspect")
	// Assert.
	if err != nil || strings.Contains(out, "status: complete") {
		t.Fatal(out)
	}
	if out, err = f.invoke(t, "abandon"); err != nil {
		t.Fatal(out)
	}
	if command(t, f.repo, nil, "git", "ls-remote", "--refs", f.remote) != f.initialRefs {
		t.Fatal("changed refs")
	}
}

func TestExplicitPushURLRewrite(t *testing.T) {
	t.Parallel()
	// Arrange.
	f := newReleaseFixture(t)
	command(t, f.repo, nil, "git", "config", "remote.origin.pushurl", f.remote)
	other := filepath.Join(t.TempDir(), "other remote.git")
	command(t, f.repo, nil, "git", "init", "--bare", other)
	command(t, f.repo, nil, "git", "config", "url."+other+".pushInsteadOf", f.remote)
	// Act.
	out, err := f.invoke(t, "inspect")
	// Assert.
	if err == nil || !strings.Contains(out, "rewrite") {
		t.Fatal(out)
	}
}

func TestMakeProfileFailures(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ target, file, source, want string }{
		{"test", "probe.go", "package probe\nvar _ = Missing", "undefined: Missing"},
		{"test-integration", "probe.go", "//go:build integration\n\npackage probe\nvar _ = Missing", "undefined: Missing"},
		{"bench", "probe_test.go", "//go:build integration\n\npackage probe\nimport \"testing\"\nfunc BenchmarkBackend(b *testing.B){ b.Skip(\"missing backend\") }", "missing backend"},
		{"fuzz", "only_test.go", "//go:build fuzz\n\npackage probe\nimport \"testing\"\nfunc TestFixture(t *testing.T){t.Fatal(\"fuzz-only test executed\")}", "fuzz-only test executed"},
		{"fuzz", "empty_test.go", "//go:build fuzz\n\npackage probe\nvar _ = Missing", "undefined: Missing"},
		{"fuzz", "probe_test.go", "//go:build fuzz\n\npackage probe\nimport \"testing\"\nfunc FuzzUnavailable(f *testing.F){ f.Skip(\"missing backend\") }", "missing backend"},
		{"test-integration", "probe_test.go", "//go:build integration\n\npackage probe\nimport \"testing\"\nfunc TestMain(m *testing.M){}\nfunc TestProcessCrashRecovery(t *testing.T){ t.Fatal(\"not reached\") }", "unselected 1"},
		{"fuzz", "probe_test.go", "//go:build fuzz\n\npackage probe\nimport \"testing\"\nfunc FuzzSeed(f *testing.F){ f.Add(\"sample\"); f.Fuzz(func(t *testing.T, s string){ t.Skip(\"missing seed backend\") }) }", "missing seed backend"},
		{"test", "probe_test.go", "package probe\nimport \"testing\"\nfunc TestSkipped(t *testing.T){ t.Skip(\"fixture unavailable\") }", "skipped 1"},
		{"test", "probe_test.go", "package probe\nimport (\"testing\"; \"os\")\nfunc TestMain(m *testing.M){m.Run();os.Exit(0)}\nfunc TestFails(t *testing.T){t.Fatal(\"actual failure\")}", "failed 1"},
		{"bench", "probe_test.go", "package probe\nimport (\"testing\"; \"os\")\nfunc TestMain(m *testing.M){m.Run();os.Exit(0)}\nfunc BenchmarkFails(b *testing.B){b.Fatal(\"actual failure\")}", "failed 1"},
		{"cover", "probe_test.go", "package probe\nimport \"testing\"\nfunc TestCoverage(t *testing.T){ t.Skip(\"no fixture\") }", "no fixture"},
	} {
		t.Run(tc.target, func(t *testing.T) {
			t.Parallel()
			// Arrange.
			dir := t.TempDir()
			for _, file := range []string{"Makefile", "scripts/check.py", "scripts/testdata/declarations.go"} {
				write(t, filepath.Join(dir, file), read(t, filepath.Join(repoRoot(t), file)))
			}
			write(t, filepath.Join(dir, "go.mod"), []byte("module example.invalid/fixture\n\ngo 1.27.5\n"))
			write(t, filepath.Join(dir, tc.file), []byte(tc.source+"\n"))
			// Act.
			cmd := exec.CommandContext(t.Context(), "make", tc.target)
			cmd.Dir = dir
			out, err := cmd.CombinedOutput()
			// Assert.
			if err == nil || !strings.Contains(string(out), tc.want) {
				t.Fatalf("%v %s", err, out)
			}
		})
	}
}

func retainPatch(t *testing.T, f releaseFixture) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "/bin/bash", "scripts/release.sh", "patch")
	cmd.Dir = f.repo
	cmd.Stdin = strings.NewReader("n\n")
	if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "candidate retained") {
		t.Fatal(string(out))
	}
}

func TestFailClosed(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"unreadable-index", "manifest-symlink", "complete-proof"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			// Arrange.
			f := newReleaseFixture(t)
			op, want, record := arrangeReleaseFault(t, f, mode)
			before := command(t, f.repo, nil, "git", "ls-remote", "--refs", f.remote)
			// Act.
			out, err := f.invoke(t, op)
			// Assert.
			if err == nil || !strings.Contains(out, want) {
				t.Fatalf("%v %s", err, out)
			}
			if command(t, f.repo, nil, "git", "ls-remote", "--refs", f.remote) != before {
				t.Fatal("publication changed")
			}
			if op == "patch" {
				if _, err = os.Stat(record); !os.IsNotExist(err) {
					t.Fatalf("unexpected active: %v", err)
				}
			}
		})
	}
}

func TestScannerOffline(t *testing.T) {
	// Arrange. This OSV entry exists only in the test database.
	dir := t.TempDir()
	db := filepath.Join(dir, "db")
	write(t, filepath.Join(db, "GO-2099-0001.json"), []byte(`{
  "id":"GO-2099-0001","modified":"2026-01-01T00:00:00Z",
  "database_specific":{"url":"https://example.invalid/GO-2099-0001"},
  "summary":"Synthetic fixture",
  "affected":[{
   "package":{"name":"stdlib","ecosystem":"Go"},
   "ranges":[{"type":"SEMVER","events":[{"introduced":"0"}]}],
   "ecosystem_specific":{"imports":[{"path":"strings","symbols":["Contains"]}]}
  }]
 }`))
	write(t, filepath.Join(dir, "go.mod"), []byte("module example.invalid/check\n\ngo 1.27.5\n"))
	write(
		t,
		filepath.Join(dir, "main.go"),
		[]byte("package main\nimport \"strings\"\nfunc main(){println(strings.Contains(\"foo\",\"f\"))}\n"),
	)
	// This temporary module lives outside the caller’s workspace.
	t.Setenv("GOWORK", "off")
	goroot := command(t, dir, nil, "go", "env", "GOROOT")
	t.Setenv("GOPROXY", "off")
	t.Setenv("GOTOOLCHAIN", "local")
	t.Setenv("PATH", filepath.Join(goroot, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"))
	dbURL := (&url.URL{Scheme: "file", Path: db}).String()
	tool := command(t, dir, nil, "govulncheck", "-db="+dbURL, "-version")
	if !strings.Contains(tool, "Scanner: govulncheck@v1.11.0") {
		t.Fatal(tool)
	}
	// Act.
	cmd := exec.CommandContext(t.Context(), "govulncheck", "-db="+dbURL, "./...")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	// Assert.
	if err == nil || cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 3 ||
		!strings.Contains(string(out), "GO-2099-0001") || !strings.Contains(string(out), "strings.Contains") {
		t.Fatalf("unexpected offline scan: %v %s", err, out)
	}
}

func arrangeReleaseFault(t *testing.T, f releaseFixture, mode string) (string, string, string) {
	t.Helper()
	op, want := "patch", "cannot read source status"
	record := filepath.Join(f.repo, ".git/library-releases/active")
	switch mode {
	case "unreadable-index":
		write(t, filepath.Join(f.repo, ".git/index"), []byte("damaged"))
	case "manifest-symlink":
		want = "invalid manifest"
		write(t, filepath.Join(f.repo, "dummy"), nil)
		if err := os.Symlink("../../dummy", filepath.Join(f.repo, "packages/test/go.sum")); err != nil {
			t.Fatal(err)
		}
		command(t, f.repo, nil, "git", "add", ".")
		command(t, f.repo, nil, "git", "commit", "--no-gpg-sign", "-m", "symlink")
	case "complete-proof":
		if out, err := f.invoke(t, op); err != nil {
			t.Fatal(out)
		}
		write(t, filepath.Join(record, "passed"), []byte("other"))
		op, want = "resume", "gate evidence changed"
	}
	return op, want, record
}

func TestRejectTruncatedInventory(t *testing.T) {
	t.Parallel()
	// Arrange.
	f := newReleaseFixture(t)
	retainPatch(t, f)
	refs := filepath.Join(f.repo, ".git/library-releases/active/refs")
	data := read(t, refs)
	write(t, refs, data[:len(data)-1])
	for _, op := range []string{"inspect", "resume", "finish"} {
		// Act.
		out, err := f.invoke(t, op)
		// Assert.
		if err == nil || !strings.Contains(out, "ref inventory record changed") {
			t.Fatalf("%s %v %s", op, err, out)
		}
		if command(t, f.repo, nil, "git", "ls-remote", "--refs", f.remote) != f.initialRefs {
			t.Fatal("truncated publication")
		}
	}
}

func TestRejectUndiscoveredModule(t *testing.T) {
	t.Parallel()
	// Arrange.
	f := newReleaseFixture(t)
	write(t, filepath.Join(f.repo, "packages/third/module"), []byte("module example.invalid/fixture/packages/third\n"))
	if err := os.Symlink("module", filepath.Join(f.repo, "packages/third/go.mod")); err != nil {
		t.Fatal(err)
	}
	command(t, f.repo, nil, "git", "add", ".")
	command(t, f.repo, nil, "git", "commit", "--no-gpg-sign", "-m", "unlisted module")
	// Act.
	out, err := f.invoke(t, "patch")
	// Assert.
	if err == nil || !strings.Contains(out, "tracked inventory mismatch") {
		t.Fatal(out)
	}
	if _, err = os.Stat(filepath.Join(f.repo, ".git/library-releases/active")); !os.IsNotExist(err) {
		t.Fatal("unexpected active")
	}
	if command(t, f.repo, nil, "git", "ls-remote", "--refs", f.remote) != f.initialRefs {
		t.Fatal("unexpected publication")
	}
}

func TestRejectLocalReceiverSwap(t *testing.T) {
	t.Parallel()
	// Arrange. The same URL now resolves to another copy of the same refs.
	f := newReleaseFixture(t)
	link := filepath.Join(t.TempDir(), "destination")
	other := filepath.Join(t.TempDir(), "replacement.git")
	command(t, f.repo, nil, "git", "clone", "--bare", "--no-local", f.remote, other)
	if err := os.Symlink(f.remote, link); err != nil {
		t.Fatal(err)
	}
	command(t, f.repo, nil, "git", "remote", "set-url", "origin", link)
	retainPatch(t, f)
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, link); err != nil {
		t.Fatal(err)
	}
	// Act.
	out, err := f.invoke(t, "resume")
	// Assert.
	if err == nil || !strings.Contains(out, "origin repository changed") {
		t.Fatal(out)
	}
	for _, repo := range []string{f.remote, other} {
		if command(t, f.repo, nil, "git", "ls-remote", "--refs", repo) != f.initialRefs {
			t.Fatal("receiver changed")
		}
	}
}

func TestBareBenchmarkName(t *testing.T) {
	t.Parallel()
	// Arrange.
	dir := t.TempDir()
	for _, file := range []string{"Makefile", "scripts/check.py", "scripts/testdata/declarations.go"} {
		write(t, filepath.Join(dir, file), read(t, filepath.Join(repoRoot(t), file)))
	}
	write(t, filepath.Join(dir, "go.mod"), []byte("module example.invalid/bench\n\ngo 1.27.5\n"))
	write(
		t,
		filepath.Join(dir, "bench_test.go"),
		[]byte("package bench\nimport \"testing\"\nfunc Benchmark(b *testing.B){for b.Loop(){}}\n"),
	)
	// Act.
	out := command(t, dir, nil, "make", "bench")
	// Assert.
	if !strings.Contains(out, "finished 1 skipped 0 [] unselected 0") {
		t.Fatal(out)
	}
}

func TestSplitBenchmarkOutput(t *testing.T) {
	t.Parallel()
	// Arrange.
	dir := t.TempDir()
	write(t, filepath.Join(dir, "check.py"), read(t, filepath.Join(repoRoot(t), "scripts/check.py")))
	write(t, filepath.Join(dir, "events"), []byte(`{"Package":"p","Action":"output","Output":"BenchmarkWork/sub-10  \t"}
{"Package":"q","Action":"output","Output":"other package\n"}
{"Package":"p","Action":"output","Output":"1000000  14.43 ns/op\n"}
`))
	// Act.
	out := command(t, dir, nil, "python3", "-B", "-c",
		"import check; check.report('bench', ['cat', 'events'], {('p','BenchmarkWork')})")
	// Assert.
	if !strings.Contains(out, "finished 1 skipped 0 [] unselected 0") {
		t.Fatal(out)
	}
}

func TestResumeAfterScannerFailureRetainsLiveReceipt(t *testing.T) {
	t.Parallel()
	// Arrange.
	f := newReleaseFixture(t)
	write(t, filepath.Join(f.repo, "fail-once"), nil)
	command(t, f.repo, nil, "git", "add", "fail-once")
	command(t, f.repo, nil, "git", "commit", "--no-gpg-sign", "-m", "fail scanner once")
	if out, err := f.invoke(t, "patch"); err == nil || !strings.Contains(out, "candidate failed vuln") {
		t.Fatal(out)
	}
	if command(t, f.repo, nil, "git", "ls-remote", "--refs", f.remote) != f.initialRefs {
		t.Fatal("published before gate passed")
	}
	// Act.
	out, err := f.invoke(t, "resume")
	// Assert.
	if err != nil {
		t.Fatal(out)
	}
	order := string(read(t, filepath.Join(f.repo, ".git/library-releases/active/gate-order")))
	if strings.Count(order, "test-live\n") != 1 || strings.Count(order, "vuln\n") != 2 {
		t.Fatal(order)
	}
}

func rejectFirstPush(t *testing.T, f releaseFixture) {
	t.Helper()
	hook := filepath.Join(f.remote, "hooks/pre-receive")
	write(t, hook, []byte("#!/bin/sh\nexit 1\n"))
	if err := os.Chmod(hook, 0700); err != nil {
		t.Fatal(err)
	}
	if out, err := f.invoke(t, "patch"); err == nil || !strings.Contains(out, "publication none") {
		t.Fatal(out)
	}
	if err := os.Remove(hook); err != nil {
		t.Fatal(err)
	}
}

func TestResumeDetectsMainOnlyDelivery(t *testing.T) {
	t.Parallel()
	// Arrange.
	f := newReleaseFixture(t)
	rejectFirstPush(t, f)
	command(t, f.repo, nil, "git", "push", "--no-signed", "origin", "main")
	before := command(t, f.repo, nil, "git", "ls-remote", "--refs", f.remote)
	// Act.
	inspection, inspectErr := f.invoke(t, "inspect")
	out, err := f.invoke(t, "resume")
	// Assert.
	if inspectErr != nil || !strings.Contains(inspection, "status: partial") || err == nil ||
		command(t, f.repo, nil, "git", "ls-remote", "--refs", f.remote) != before {
		t.Fatal(inspection, out)
	}
}

func TestResumeWhenMainWasAlreadyPublished(t *testing.T) {
	t.Parallel()
	// Arrange.
	f := newReleaseFixture(t)
	command(t, f.repo, nil, "git", "push", "--no-signed", "origin", "main")
	rejectFirstPush(t, f)
	// Act.
	inspection, inspectErr := f.invoke(t, "inspect")
	out, err := f.invoke(t, "resume")
	// Assert.
	if inspectErr != nil || !strings.Contains(inspection, "status: none") || err != nil {
		t.Fatal(inspection, out)
	}
}
