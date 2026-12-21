"""Build dependency-first file proxy archives from the release checkout."""
import graphlib
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import zipfile


def output(directory, *args):
    return subprocess.check_output(args, cwd=directory, text=True).strip()


def go(directory, *args):
    return output(directory, "go", *args)


def archive(directory, path, version, files):
    folder = Path(os.environ["GOMODCACHE"]).parent / "proxy" / path / "@v"
    folder.mkdir(parents=True, exist_ok=True)
    (folder / "list").write_text(version + "\n")
    (folder / (version + ".info")).write_text(json.dumps({
        "Version": version, "Time": "2000-01-01T00:00:00Z"}))
    (folder / (version + ".mod")).write_bytes((directory / "go.mod").read_bytes())
    if (directory / "go.sum").exists():
        files.add(Path("go.sum"))
    with zipfile.ZipFile(folder / (version + ".zip"), "w") as bundle:
        prefix = path + "@" + version + "/"
        for name in sorted(files):
            source = directory / name
            if not source.is_symlink() and source.is_file():
                bundle.write(source, prefix + str(name))
        if Path("LICENSE").exists() and Path("LICENSE") not in files:
            bundle.write("LICENSE", prefix + "LICENSE")


def main(record, version):
    paths = (record / "module-paths").read_text().splitlines()
    directories = dict(zip(paths, map(Path, (record / "modules").read_text().splitlines())))
    files = {directory: set() for directory in directories.values()}
    tracked = output(".", "git", "-c", "commit.gpgSign=false", "-c", "tag.gpgSign=false", "-c", "push.gpgSign=false", "ls-files", "-z")
    paths_in_tree = [Path(name) for name in tracked.split("\0") if name]
    # Even non-release modules (such as test consumers) own their whole subtree.
    roots = {file.parent for file in paths_in_tree if file.name == "go.mod"}
    for file in paths_in_tree:
        owner = next(parent for parent in file.parents if parent in roots)
        if owner in files and "vendor" not in file.relative_to(owner).parts:
            files[owner].add(file.relative_to(owner))
    graph = {}
    for path, directory in directories.items():
        mod = json.loads(go(directory, "mod", "edit", "-json"))
        if mod.get("Replace") or mod["Module"]["Path"] != path:
            sys.exit("unexpected replacement or module identity: " + path)
        graph[path] = {req["Path"] for req in mod.get("Require") or []
                       if req["Path"] in directories}
    for path in graphlib.TopologicalSorter(graph).static_order():
        directory = directories[path]
        for filename in ("go.mod", "go.sum"):
            if (directory / filename).is_symlink():
                sys.exit("symlink in module manifests")
        if graph[path]:
            go(directory, "mod", "tidy")
        archive(directory, path, version, files[directory])
        go(directory, "mod", "verify")
        go(directory, "list", "-mod=readonly", "-deps", "-test", "./...")

    consumer = Path(tempfile.mkdtemp(prefix="consumer.", dir=record))
    go(consumer, "mod", "init", "consumer.invalid/check")
    imports = []
    for path, directory in directories.items():
        go(consumer, "mod", "edit", "-require=" + path + "@" + version)
        packages = go(directory, "list", "-f", "{{.Name}} {{.ImportPath}}", "./...")
        for line in packages.splitlines():
            name, package = line.split()
            if name != "main" and "internal" not in package.split("/"):
                imports.append('_ "' + package + '"')
            if name == "main":
                go(consumer, "build", "-mod=mod", "-o", os.devnull, package)
    if not imports:
        sys.exit("no public package to import")
    (consumer / "consumer.go").write_text("package consumer\nimport (\n" +
                                          "\n".join(imports) + "\n)\n")
    go(consumer, "build", "-mod=mod", ".")
    for path in paths:
        selected = go(consumer, "list", "-mod=readonly", "-m", path)
        if selected != path + " " + version:
            sys.exit("unexpected selection: " + selected)
        print("consumer:", selected)


if __name__ == "__main__":
    main(Path(sys.argv[1]), sys.argv[2])
