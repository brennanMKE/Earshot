package main

import (
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestParseAdvertise(t *testing.T) {
	for setting, want := range map[string]*advertisement{
		"auto":                          nil,
		"off":                           nil,
		"https://name.example/earshot/": {"https", "name.example", 443, "/earshot"},
		"https://name.example:8443":     {"https", "name.example", 8443, "/"},
		"http://name.example/":          {"http", "name.example", 80, "/"},
	} {
		got, err := parseAdvertise(setting)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %+v, %v", setting, got, err)
		}
	}
	for _, setting := range []string{
		"", "on", "name.example", "ftp://name.example", "https://", "https://user:secret@name.example",
		"https://name.example?a=b", "https://name.example#a", "https://name.example:0", "https://name.example:70000",
		"https://name.example/my%20app", "https://name.example/a//b", "https://name.example/a/../b", "https://name.example/..",
		"https://[::1]:8090", "https://näme.example", "https://name.example/" + strings.Repeat("a", 255),
	} {
		if _, err := parseAdvertise(setting); err == nil {
			t.Errorf("%q was accepted", setting)
		} else if strings.Contains(err.Error(), "secret") {
			t.Errorf("the error repeats the setting: %v", err)
		}
	}
}

func TestAutomatic(t *testing.T) {
	for address, want := range map[string]bool{
		"0.0.0.0": true, "::": true, "127.0.0.1": false, "::1": false, "192.168.1.2": false, "100.64.0.1": false,
	} {
		got := automatic(&net.TCPAddr{IP: net.ParseIP(address), Port: 8090})
		if (got != nil) != want {
			t.Errorf("%s: %+v", address, got)
		}
	}
}

func TestArguments(t *testing.T) {
	got := advertisement{"https", "name.example", 443, "/earshot"}.arguments(false, featureTranscription|featureEndOfTurn, "0123456789ab")
	want := []string{"-R", "", "_earshot._tcp", "local", "443", "txtvers=1", "scheme=https", "path=/earshot",
		"host=name.example", "api=1", "auth=bearer", "features=3", "name=Earshot", "version=" + version,
		"commit=0123456789ab", "repo=https://github.com/brennanMKE/Earshot"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%q", got)
	}
	got = advertisement{scheme: "http", port: 8090, path: "/"}.arguments(true, featureEndOfTurn, "")
	if text := strings.Join(got, " "); strings.Contains(text, "host=") || strings.Contains(text, "commit=") ||
		!strings.Contains(text, " auth=none features=2 ") {
		t.Errorf("%q", got)
	}
}

func TestCommitFrom(t *testing.T) {
	revision := debug.BuildSetting{Key: "vcs.revision", Value: "0123456789abcdef0123456789abcdef01234567"}
	for want, settings := range map[string][]debug.BuildSetting{
		"":                   {{Key: "vcs.modified", Value: "true"}},
		"0123456789ab":       {revision, {Key: "vcs.modified", Value: "false"}},
		"0123456789ab-dirty": {revision, {Key: "vcs.modified", Value: "true"}},
	} {
		if got := commitFrom(settings); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

// fakeDNSSD writes its process ID and arguments, then runs like dns-sd until it is stopped.
func fakeDNSSD(t *testing.T) (command, record string) {
	t.Helper()
	directory := t.TempDir()
	command, record = filepath.Join(directory, "dns-sd"), filepath.Join(directory, "record")
	script := "#!/bin/sh\necho \"$$ $*\" > '" + record + ".part'\nmv '" + record + ".part' '" + record + "'\nexec sleep 60\n"
	if err := os.WriteFile(command, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return command, record
}

func recorded(t *testing.T, record string) (pid int, arguments string) {
	t.Helper()
	eventually(t, "dns-sd to start", func() bool { _, err := os.Stat(record); return err == nil })
	data, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	first, rest, _ := strings.Cut(strings.TrimSpace(string(data)), " ")
	if pid, err = strconv.Atoi(first); err != nil {
		t.Fatal(err)
	}
	return pid, rest
}

func eventually(t *testing.T, what string, ready func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !ready(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

func gone(pid int) func() bool {
	return func() bool { return syscall.Kill(pid, 0) == syscall.ESRCH }
}

func TestAdvertiseStopsWithTheServer(t *testing.T) {
	command, record := fakeDNSSD(t)
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	wait := advertise(ctx, command, []string{"-R", "name"})
	pid, arguments := recorded(t, record)
	if arguments != "-R name" {
		t.Errorf("arguments: %q", arguments)
	}
	stop()
	wait()
	eventually(t, "dns-sd to stop", gone(pid))
}

func TestAdvertiseFailureReturns(t *testing.T) {
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		advertise(context.Background(), filepath.Join(t.TempDir(), "missing"), nil)()
	}()
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("still waiting for a command that does not exist")
	}
}

// The test binary runs itself as a server that is killed without a chance to clean up.
func TestAdvertiseEndsWhenServerIsKilled(t *testing.T) {
	if command := os.Getenv("EARSHOT_TEST_DNS_SD"); command != "" {
		advertise(context.Background(), command, nil)()
		return
	}
	command, record := fakeDNSSD(t)
	server := exec.Command(os.Args[0], "-test.run=^TestAdvertiseEndsWhenServerIsKilled$")
	server.Env = append(os.Environ(), "EARSHOT_TEST_DNS_SD="+command)
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	pid, _ := recorded(t, record)
	if err := server.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = server.Wait()
	eventually(t, "dns-sd to stop", gone(pid))
}
