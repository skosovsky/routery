//go:build e2e

package infratest_test

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	consumerVersion = "v0.9.0-rc.1"
	library         = "github.com/skosovsky/routery"
	streamAdapter   = library + "/integration/prompty"
)

func TestE2EConsumerUsesAllReleaseModules(t *testing.T) {
	root := repoRoot(t)
	modules := strings.Split(command(t, root, nil, "make", "--no-print-directory", "-s", "modules"), "\n")
	work := t.TempDir()
	proxy := filepath.Join(work, "proxy")
	var paths, base []string
	for _, module := range modules {
		path := command(t, filepath.Join(root, module), nil, "go", "list", "-m", "-f", "{{.Path}}")
		paths = append(paths, path)
		if path != streamAdapter {
			base = append(base, path)
		}
	}
	if len(base) != 9 || !slices.Contains(paths, streamAdapter) {
		t.Fatal(paths)
	}
	for i, module := range modules {
		buildModuleArtifact(t, root, work, proxy, module, paths[i], paths)
	}
	third := thirdPartyCache(t, root, work, modules)
	t.Run("published", func(t *testing.T) {
		checkInstalled(t, root, base, "v0.7.3", "", third+",https://proxy.golang.org")
	})
	t.Run("candidate", func(t *testing.T) {
		sources := fileProxy(proxy) + "," + third
		missingArchive(t, proxy, sources)
		checkInstalled(t, root, paths, consumerVersion, proxy, sources)
	})
}

func fileProxy(dir string) string {
	return (&url.URL{Scheme: "file", Path: filepath.ToSlash(dir)}).String()
}

// Preload only external pins, even on a clean CI runner. No Routery module
// may enter this cache. The candidate resolver has no public proxy.
func thirdPartyCache(t *testing.T, root, work string, modules []string) string {
	t.Helper()
	cache := command(t, root, nil, "go", "env", "GOMODCACHE")
	dir := filepath.Join(work, "third")
	write(t, filepath.Join(dir, "go.mod"), []byte("module consumer.example/preload\n\ngo 1.27.5\n"))
	args := []string{"go", "mod", "download"}
	for _, module := range modules {
		if _, err := os.Stat(filepath.Join(root, module, "go.sum")); os.IsNotExist(err) {
			continue
		}
		for line := range strings.Lines(string(read(t, filepath.Join(root, module, "go.sum")))) {
			fields := strings.Fields(line)
			if len(fields) == 3 && !strings.HasPrefix(fields[0], library) {
				args = append(args, fields[0]+"@"+strings.TrimSuffix(fields[1], "/go.mod"))
			}
		}
	}
	env := consumerEnv(dir, fileProxy(filepath.Join(cache, "cache", "download"))+",https://proxy.golang.org")
	slices.Sort(args[3:])
	command(t, dir, env, slices.Compact(args)...)
	// Graph-only modules also need .info files, even when no package imports them.
	for _, module := range modules {
		stage := filepath.Join(dir, "graphs", module)
		write(t, filepath.Join(stage, "go.mod"), read(t, filepath.Join(root, module, "go.mod")))
		command(t, stage, env, "go", "mod", "edit", "-dropreplace="+library, "-droprequire="+library)
		command(t, stage, env, "go", "list", "-mod=mod", "-m", "all")
	}
	download := filepath.Join(dir, "cache", "cache", "download")
	if _, err := os.Stat(filepath.Join(download, library)); !os.IsNotExist(err) {
		t.Fatal("Routery in external cache", err)
	}
	return fileProxy(download)
}

func consumerEnv(dir, sources string) []string {
	return []string{
		"GOPROXY=" + sources,
		"GOPRIVATE=",
		"GONOPROXY=none",
		"GONOSUMDB=" + library,
		"GOMODCACHE=" + filepath.Join(
			dir,
			"cache",
		),
		"GOPATH=" + filepath.Join(dir, "path"),
		"GOFLAGS=-modcacherw",
		"GOTOOLCHAIN=local",
	}
}

func missingArchive(t *testing.T, proxy, sources string) {
	t.Helper()
	dir := t.TempDir()
	name := filepath.Join(proxy, streamAdapter, "@v", consumerVersion+".zip")
	data := read(t, name)
	if err := os.Remove(name); err != nil {
		t.Fatal(err)
	}
	defer write(t, name, data)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "mod", "download", streamAdapter+"@"+consumerVersion)
	cmd.Dir = dir
	cmd.Env = append(append(os.Environ(), "GOWORK=off"), consumerEnv(dir, sources)...)
	out, err := cmd.CombinedOutput()
	if err == nil || !bytes.Contains(out, []byte(consumerVersion+".zip")) ||
		!bytes.Contains(out, []byte("no such file")) {
		t.Fatalf("missing archive: %v %s", err, out)
	}
	t.Logf("expected missing archive: %s", out)
}

func checkInstalled(t *testing.T, root string, paths []string, version, proxy, sources string) {
	t.Helper()
	dir := t.TempDir()
	cache := t.TempDir()
	env := consumerEnv(cache, sources)
	published := proxy == ""
	if published {
		env = append(env, "GONOSUMDB=none", "GOSUMDB=sum.golang.org")
	}
	var manifest, imports strings.Builder
	manifest.WriteString("module consumer.example/routery\n\ngo 1.27.5\n\nrequire (\n")
	for _, path := range paths {
		manifest.WriteString(path + " " + version + "\n")
		if path == library+"/ext/redis" {
			imports.WriteString("redis " + strconv.Quote(path) + "\n")
		} else if path != streamAdapter && path != library {
			imports.WriteString("_ " + strconv.Quote(path) + "\n")
		}
	}
	write(t, filepath.Join(dir, "go.mod"), []byte(manifest.String()+")\n"))
	write(
		t,
		filepath.Join(dir, "imports.go"),
		[]byte(
			"package main\nimport (\n"+imports.String()+")\nvar _ = redis.NewStringRouteHandler[int]\nconst published="+strconv.FormatBool(
				published,
			)+"\n",
		),
	)
	program := section(t, root, "README.md", "```go\n", "\n```")
	write(t, filepath.Join(dir, "main.go"), []byte(program))
	example := section(t, root, "example_test.go", "func ExampleRouteTable_callerTypes() {", "\n}")
	write(
		t,
		filepath.Join(dir, "example_test.go"),
		[]byte(
			"package main\nimport (\"context\";\"fmt\";\""+library+"\")\nfunc Example_callerTypes() {"+example+"\n}\n",
		),
	)
	for _, file := range []string{"installed_test.go", "stream_test.go"} {
		if published && file == "stream_test.go" {
			continue
		}
		write(t, filepath.Join(dir, file), read(t, filepath.Join(root, "internal/infratest/testdata/installed", file)))
	}
	run := func(args ...string) string { return command(t, dir, env, append([]string{"go"}, args...)...) }
	run("mod", "tidy")
	graph := run("list", "-m", "all")
	if !published && (!strings.Contains(graph, "go.mongodb.org/mongo-driver/v2 v2.11.0\n") ||
		strings.Contains(graph, "go.mongodb.org/mongo-driver v1.")) {
		t.Fatal("candidate must select MongoDB Driver v2 only")
	}
	deps := run("list", "-deps", "-test", "-f", "{{if .Module}}{{.ImportPath}} {{.Module.Version}}{{end}}", "./...")
	verifyInstalled(t, paths, dir, cache, proxy, version, graph, deps)
	run("mod", "verify")
	unexpected := run(
		"list",
		"-deps",
		"-f",
		"{{if not .Standard}}{{if ne .Module.Path \""+library+"\"}}{{.ImportPath}}{{end}}{{end}}",
		library,
		library+"/policy/...",
	)
	if unexpected != "" {
		t.Fatal(unexpected)
	}
	run("build", "./...")
	if got := run("run", "."); got != "answer local hello" {
		t.Fatal(got)
	} else {
		t.Log(got)
	}
	t.Log(run("test", "-count=1", "-race", "-timeout=60s", "-v", "./..."))
}

func section(t *testing.T, root, file, start, end string) string {
	t.Helper()
	_, rest, ok := strings.Cut(string(read(t, filepath.Join(root, file))), start)
	body, _, found := strings.Cut(rest, end)
	if !ok || !found {
		t.Fatal(file)
	}
	return body
}

func verifyInstalled(t *testing.T, paths []string, dir, cache, proxy, version, graph, deps string) {
	t.Helper()
	if strings.Contains(graph, "=>") || strings.Contains(string(read(t, filepath.Join(dir, "go.mod"))), "replace") {
		t.Fatal("consumer used replacements")
	}
	for _, path := range paths {
		want := path + " " + version
		if !slices.Contains(strings.Split(graph, "\n"), want) || !slices.Contains(strings.Split(deps, "\n"), want) {
			t.Fatal("missing module or package", want)
		}
		for _, ext := range []string{".info", ".mod", ".zip"} {
			name := filepath.Join(path, "@v", version+ext)
			data := read(t, filepath.Join(cache, "cache/cache/download", name))
			if proxy != "" && !bytes.Equal(data, read(t, filepath.Join(proxy, name))) {
				t.Fatal("different source", name)
			}
		}
		t.Log("graph + compiled", want)
	}
}
func buildModuleArtifact(t *testing.T, root, work, proxy, module, path string, paths []string) {
	t.Helper()
	original := filepath.Join(root, module)
	prepared := prepareModuleManifest(t, original, filepath.Join(work, "manifests", module), paths)
	destination := filepath.Join(proxy, filepath.FromSlash(path), "@v")
	write(t, filepath.Join(destination, consumerVersion+".mod"), prepared)
	write(
		t,
		filepath.Join(destination, consumerVersion+".info"),
		[]byte(`{"Version":"`+consumerVersion+`","Time":"2026-10-09T00:00:00Z"}`),
	)
	write(t, filepath.Join(destination, "list"), []byte(consumerVersion+"\n"))
	writeModuleZip(t, filepath.Join(destination, consumerVersion+".zip"), original, path, prepared)
}

func prepareModuleManifest(t *testing.T, original, stage string, paths []string) []byte {
	t.Helper()
	write(t, filepath.Join(stage, "go.mod"), read(t, filepath.Join(original, "go.mod")))
	var manifest struct {
		Require []struct {
			Path string `json:"Path"`
		} `json:"Require"`
	}
	if err := json.Unmarshal([]byte(command(t, stage, nil, "go", "mod", "edit", "-json")), &manifest); err != nil {
		t.Fatal(err)
	}
	for _, dependency := range paths {
		for _, requirement := range manifest.Require {
			if requirement.Path == dependency {
				command(t, stage, nil, "go", "mod", "edit", "-require="+dependency+"@"+consumerVersion)
			}
		}
		command(t, stage, nil, "go", "mod", "edit", "-dropreplace="+dependency)
	}
	return read(t, filepath.Join(stage, "go.mod"))
}

func writeModuleZip(t *testing.T, destination, original, path string, prepared []byte) {
	t.Helper()
	file, err := os.Create(destination)
	if err != nil {
		t.Fatal(err)
	}
	archive := zip.NewWriter(file)
	err = filepath.WalkDir(original, func(current string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		return addModuleEntry(archive, original, current, path, prepared, entry)
	})
	archiveErr := archive.Close()
	fileErr := file.Close()
	if err != nil || archiveErr != nil || fileErr != nil {
		t.Fatalf("module archive: walk=%v zip=%v file=%v", err, archiveErr, fileErr)
	}
}

func addModuleEntry(archive *zip.Writer, original, current, path string, prepared []byte, entry fs.DirEntry) error {
	relative, relErr := filepath.Rel(original, current)
	if relErr != nil || relative == "." {
		return relErr
	}
	if entry.IsDir() {
		if strings.HasPrefix(entry.Name(), ".") || entry.Name() == "vendor" {
			return filepath.SkipDir
		}
		if _, statErr := os.Stat(filepath.Join(current, "go.mod")); statErr == nil {
			return filepath.SkipDir
		}
		return nil
	}
	if !entry.Type().IsRegular() || entry.Name() == "go.work" || entry.Name() == "go.work.sum" {
		return nil
	}
	data, readErr := os.ReadFile(current)
	if readErr != nil {
		return readErr
	}
	if relative == "go.mod" {
		data = prepared
	}
	writer, createErr := archive.Create(path + "@" + consumerVersion + "/" + filepath.ToSlash(relative))
	if createErr != nil {
		return createErr
	}
	_, writeErr := writer.Write(data)
	return writeErr
}
