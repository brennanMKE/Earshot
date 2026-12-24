package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"earshot/internal/download"
	"earshot/internal/mlx"
)

// TestSetupHelper is not a test: it is the server and the launchctl of the tests here.
func TestSetupHelper(t *testing.T) {
	args := flag.Args()
	if version := os.Getenv("EARSHOT_TEST_SERVER"); version != "" {
		if strings.HasSuffix(version, "-broken") {
			os.Exit(1)
		}
		http.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprintln(w, "ok "+version) })
		fmt.Fprintln(os.Stderr, http.ListenAndServe(option(args, "--addr", ""), nil))
		os.Exit(1)
	}
	state := os.Getenv("EARSHOT_TEST_LAUNCHCTL")
	if state == "" {
		t.Skip("only a helper")
	}
	data, _ := os.ReadFile(state)
	pid, _ := strconv.Atoi(string(data))
	switch args[0] {
	case "print":
		if pid == 0 {
			os.Exit(113)
		}
		fmt.Println("\truns = 1")
	case "bootout":
		if pid <= 0 { // 0 would mean this whole process group
			os.Exit(3)
		}
		_ = syscall.Kill(pid, syscall.SIGKILL)
		os.Remove(state)
	case "bootstrap":
		plist, err := os.ReadFile(args[2])
		if err != nil || pid != 0 {
			os.Exit(5)
		}
		command := plistArguments(plist)
		server := exec.Command(command[0], command[1:]...)
		server.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := server.Start(); err != nil {
			os.Exit(5)
		}
		_ = os.WriteFile(state, []byte(strconv.Itoa(server.Process.Pid)), 0o600)
	}
	os.Exit(0)
}

func helper(t *testing.T, path, first, variable, value string) string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	script := fmt.Sprintf("#!/bin/sh\n%s\nexec env %s='%s' '%s' -test.run='^TestSetupHelper$' -- \"$@\"\n", first, variable, value, self)
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

type fixture struct {
	*installer
	t        *testing.T
	output   *bytes.Buffer
	requests *atomic.Int32
	slow     *atomic.Bool // the model download stops half way
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	tools := t.TempDir()
	files := map[string][]byte{"/model": bytes.Repeat([]byte("model "), 100_000)}
	var archive bytes.Buffer
	zipped := gzip.NewWriter(&archive)
	tarred := tar.NewWriter(zipped)
	for _, h := range []tar.Header{
		{Name: "python/bin/python3.12", Mode: 0o755, Typeflag: tar.TypeReg, Size: 6},
		{Name: "python/bin/python3", Linkname: "python3.12", Typeflag: tar.TypeSymlink},
	} {
		if err := tarred.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		if h.Size > 0 {
			_, _ = tarred.Write([]byte("python"))
		}
	}
	tarred.Close()
	zipped.Close()
	files["/python"] = archive.Bytes()
	var wheel bytes.Buffer
	packed := zip.NewWriter(&wheel)
	file, _ := packed.Create("package/__init__.py")
	_, _ = file.Write([]byte("pass"))
	packed.Close()
	files["/wheel"] = wheel.Bytes()

	f := fixture{t: t, output: new(bytes.Buffer), requests: new(atomic.Int32), slow: new(atomic.Bool)}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.requests.Add(1)
		data := files[r.URL.Path]
		if r.URL.Path == "/model" && f.slow.Load() {
			w.Header().Set("Content-Length", strconv.Itoa(len(data)))
			_, _ = w.Write(data[:len(data)/2])
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
		}
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(data))
	}))
	t.Cleanup(server.Close)
	asset := func(path string) download.Asset {
		hash := sha256.Sum256(files[path])
		return download.Asset{Name: path[1:], URL: server.URL + path, Size: int64(len(files[path])), SHA256: hex.EncodeToString(hash[:])}
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	listener.Close()
	f.installer = &installer{
		home: t.TempDir(), version: "0.2.0", domain: "gui/0", address: address,
		launchctl: helper(t, filepath.Join(tools, "launchctl"), "", "EARSHOT_TEST_LAUNCHCTL", filepath.Join(tools, "state")),
		runtime:   mlx.Runtime{ID: "new", Python: asset("/python"), Packages: []download.Asset{asset("/wheel")}},
		model:     []download.Asset{asset("/model")},
		getter:    download.Getter{Client: server.Client(), Attempts: 2, Pause: time.Millisecond, Stall: 5 * time.Second},
		patience:  5 * time.Second,
		report:    &reporter{out: f.output, json: true},
	}
	f.use(f.version)
	t.Cleanup(func() { _ = exec.Command(f.launchctl, "bootout", "x").Run() })
	return f
}

// use makes this the version to install.
func (f *fixture) use(version string) {
	f.version = version
	f.program = helper(f.t, filepath.Join(f.t.TempDir(), "earshot"),
		fmt.Sprintf(`if [ "$1" = version ]; then echo '%s'; exit; fi`, version), "EARSHOT_TEST_SERVER", version)
}

func (f *fixture) events() (events []map[string]any) {
	f.t.Helper()
	for _, line := range strings.Split(strings.TrimSpace(f.output.String()), "\n") {
		var event map[string]any
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			f.t.Fatalf("not JSON: %q", line)
		}
		events = append(events, event)
	}
	f.output.Reset()
	return events
}

func (f *fixture) must(err error) {
	f.t.Helper()
	if err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) wantCode(err error, code string) {
	f.t.Helper()
	if err == nil || classify(err).code != code {
		f.t.Fatalf("got %v, want the code %s", err, code)
	}
}

func (f *fixture) wantRunning(version string) {
	f.t.Helper()
	// A server that was put back needs a moment.
	for range 100 {
		if f.healthy("http://"+f.address) == version {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	f.t.Fatalf("%q runs, want %q", f.healthy("http://"+f.address), version)
}

func (f *fixture) files() (names []string) {
	_ = filepath.WalkDir(f.home, func(path string, entry fs.DirEntry, _ error) error {
		if !entry.IsDir() {
			name, _ := filepath.Rel(f.home, path)
			names = append(names, name)
		}
		return nil
	})
	return names
}

func stepIDs(event map[string]any) string {
	var ids []string
	steps, _ := event["steps"].([]any)
	for _, s := range steps {
		ids = append(ids, s.(map[string]any)["id"].(string))
	}
	return strings.Join(ids, " ")
}

func TestSetupInstallsRepeatsAndRemoves(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := context.Background()
	f.must(f.install(ctx, true))
	if ids := stepIDs(f.events()[0]); ids != "python packages model start" {
		t.Fatalf("plan: %s", ids)
	}
	if files := f.files(); len(files) != 0 || f.requests.Load() != 0 {
		t.Fatalf("the plan changed something: %v", files)
	}

	f.must(f.install(ctx, false))
	events := f.events()
	last := events[len(events)-1]
	if events[0]["event"] != "plan" || last["event"] != "done" || last["url"] != "http://"+f.address || last["version"] != "0.2.0" {
		t.Fatalf("events: %v", events)
	}
	finished := map[any]bool{}
	for _, e := range events {
		if e["event"] == "progress" && e["done"] == e["total"] {
			finished[e["step"]] = true
		}
	}
	if len(finished) != 4 {
		t.Fatalf("finished steps: %v", finished)
	}
	f.wantRunning("0.2.0")
	if data, err := os.ReadFile(mlx.RuntimePython(f.app("runtime", "new"))); err != nil || string(data) != "python" {
		t.Fatalf("runtime: %q, %v", data, err)
	}
	if info, err := os.Stat(f.app("tokens.txt")); err != nil || info.Mode().Perm() != 0o600 || info.Size() != 0 {
		t.Fatalf("token file: %v", err)
	}
	if _, err := os.Stat(f.app("downloads")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the archives remain")
	}

	before, _ := os.Stat(f.binary())
	requests := f.requests.Load()
	f.must(f.install(ctx, false))
	if ids := stepIDs(f.events()[0]); ids != "start" || f.requests.Load() != requests {
		t.Fatalf("second plan: %s", ids)
	}
	if after, _ := os.Stat(f.binary()); !os.SameFile(before, after) {
		t.Fatal("the same version was installed again")
	}

	f.must(f.remove(ctx, false, false))
	if files := f.files(); f.loaded() || len(files) != 2 || !strings.HasSuffix(files[0], "/model") || !strings.HasSuffix(files[1], "/tokens.txt") {
		t.Fatalf("after remove: %v", files)
	}
	f.must(f.remove(ctx, true, true))
	if files := f.files(); len(files) != 0 {
		t.Fatalf("after remove with all: %v", files)
	}
	if _, err := os.Stat(filepath.Join(f.home, ".cache", "earshot")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("an empty folder for the model remains")
	}
}

// old installs version 0.1.0 like deploy/install.sh, with settings of its own.
func (f *fixture) old(version string) {
	f.t.Helper()
	program := f.program
	wanted := f.version
	f.use(version)
	f.must(os.MkdirAll(f.app("bin"), 0o700))
	f.must(os.MkdirAll(filepath.Dir(f.plist()), 0o700))
	f.must(copyFile(f.program, f.binary()))
	f.must(os.WriteFile(f.app("tokens.txt"), []byte("kept"), 0o600))
	plist, err := f.newJob(job{
		"ProgramArguments":     []any{"x", "serve", "--addr", f.address, "--queue", "2"},
		"EnvironmentVariables": map[string]any{"EARSHOT_ADVERTISE": "https://name.example/earshot"},
	}, f.address, "/old/python", filepath.Join(f.home, "models"))
	f.must(err)
	f.must(os.WriteFile(f.plist(), plist, 0o644))
	f.must(f.bootstrap(context.Background()))
	f.program, f.version = program, wanted
}

func TestSetupTakesOverOlderInstall(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.old("0.1.0")
	f.wantRunning("0.1.0")
	f.must(os.MkdirAll(f.app("runtime", "older"), 0o700))
	address := f.address
	f.address = "" // it comes from the old install
	f.must(f.install(context.Background(), false))
	f.address = address
	f.wantRunning("0.2.0")
	j, err := f.readJob()
	f.must(err)
	arguments := j.arguments()
	for name, want := range map[string]string{
		"--queue": "2", "--addr": address, "--model-dir": filepath.Join(f.home, "models"),
		"--python": mlx.RuntimePython(f.app("runtime", "new")), "--tokens-file": f.app("tokens.txt"),
	} {
		if got := option(arguments, name, ""); got != want {
			t.Errorf("%s is %q, want %q", name, got, want)
		}
	}
	if environment, _ := j["EnvironmentVariables"].(map[string]any); environment["EARSHOT_ADVERTISE"] != "https://name.example/earshot" {
		t.Errorf("environment: %v", j["EnvironmentVariables"])
	}
	if data, _ := os.ReadFile(f.app("tokens.txt")); string(data) != "kept" {
		t.Errorf("tokens: %q", data)
	}
	if _, err := os.Stat(f.app("runtime", "older")); !errors.Is(err, os.ErrNotExist) {
		t.Error("the old runtime remains")
	}
}

func TestSetupPutsOldInstallBack(t *testing.T) {
	t.Parallel()
	for name, stop := range map[string]bool{"broken": false, "cancelled": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			f.old("0.1.0")
			plist, _ := os.ReadFile(f.plist())
			f.use("0.2.0-broken")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			f.patience = time.Second
			code := "failed"
			if stop {
				f.patience, code = time.Minute, "cancelled"
				time.AfterFunc(3*time.Second, cancel)
			}
			f.wantCode(f.install(ctx, false), code)
			f.wantRunning("0.1.0")
			if now, _ := os.ReadFile(f.plist()); !bytes.Equal(now, plist) {
				t.Error("the LaunchAgent is not the one from before")
			}
			if entries, _ := os.ReadDir(f.app("bin")); len(entries) != 1 {
				t.Errorf("left in bin: %v", entries)
			}
		})
	}
}

func TestSetupFailedFirstInstall(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.use("0.2.0-broken")
	f.patience = 500 * time.Millisecond
	f.wantCode(f.install(context.Background(), false), "failed")
	for _, path := range []string{f.plist(), f.binary()} {
		if _, err := os.Stat(path); f.loaded() || !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s remains", path)
		}
	}
	f.use("0.2.0")
	requests := f.requests.Load()
	f.must(f.install(context.Background(), false))
	if f.requests.Load() != requests {
		t.Error("the second try downloaded again")
	}
}

func TestSetupContinuesAfterStop(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.slow.Store(true)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		for f.model[0].Missing(filepath.Join(f.home, ".cache", "earshot", "models", mlx.DefaultModel, "model")) != 300_000 {
			time.Sleep(10 * time.Millisecond)
		}
		cancel()
	}()
	f.wantCode(f.install(ctx, false), "cancelled")
	f.slow.Store(false)
	f.output.Reset()
	f.must(f.install(context.Background(), false))
	plan := f.events()[0]
	if ids := stepIDs(plan); ids != "model start" || plan["steps"].([]any)[0].(map[string]any)["bytes"] != 300_000.0 {
		t.Fatalf("plan: %v", plan)
	}
	f.wantRunning("0.2.0")
}

func TestSetupStopsWhenNobodyReads(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	reader, writer, err := os.Pipe()
	f.must(err)
	reader.Close()
	defer writer.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.report.out, f.report.gone = writer, cancel
	f.wantCode(f.install(ctx, false), "cancelled")
}

func TestSetupKeepsNewerVersion(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.old("0.3.0")
	f.must(f.install(context.Background(), false))
	events := f.events()
	if last := events[len(events)-1]; last["event"] != "done" || last["version"] != "0.3.0" || f.requests.Load() != 0 {
		t.Fatalf("events: %v", events)
	}
	f.must(f.stop())
	f.must(f.install(context.Background(), false))
	f.wantRunning("0.3.0")

	f = newFixture(t)
	f.old("0.3.0-broken")
	f.patience = time.Second
	f.wantCode(f.install(context.Background(), false), "newer_installed")
}

func TestSetupRefusals(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	unlock, err := f.lock()
	f.must(err)
	f.wantCode(f.install(context.Background(), false), "busy")
	f.wantCode(f.remove(context.Background(), false, false), "busy")
	unlock()

	listener, err := net.Listen("tcp", f.address)
	f.must(err)
	f.wantCode(f.install(context.Background(), true), "port_in_use")
	f.wantCode(f.install(context.Background(), false), "port_in_use")
	listener.Close()

	f.model[0].SHA256 = strings.Repeat("0", 64)
	f.wantCode(f.install(context.Background(), false), "checksum")
	f.model[0].URL = "http://127.0.0.1:1/"
	f.wantCode(f.install(context.Background(), false), "offline")
	f.wantCode(fmt.Errorf("write: %w", syscall.ENOSPC), "disk_full")
	f.model[0].Size = 1 << 50
	f.wantCode(f.install(context.Background(), false), "disk_full")
}

func TestNewer(t *testing.T) {
	order := []string{"", "0.1.0-dev", "0.1.0", "0.2.0-dev", "0.2.0", "0.10.0", "1.0.0"}
	for i, a := range order {
		for j, b := range order {
			if newer(a, b) != (i > j) {
				t.Errorf("newer(%q, %q) = %v", a, b, newer(a, b))
			}
		}
	}
	if newer("unknown", "0.1.0") {
		t.Error("an unknown version counts as newer")
	}
}

func TestPinnedRuntime(t *testing.T) {
	pinned := mlx.PinnedRuntime()
	names := []string{pinned.Python.Name}
	for _, a := range append(pinned.Packages, append(mlx.ModelFiles, pinned.Python)...) {
		if !strings.HasPrefix(a.URL, "https://") || len(a.SHA256) != 64 || a.Size <= 0 {
			t.Errorf("bad asset: %+v", a)
		}
		names = append(names, a.Name)
	}
	if slices.Contains(names, "") || len(pinned.ID) != 12 {
		t.Error("incomplete runtime")
	}
}
