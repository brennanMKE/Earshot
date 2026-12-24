package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func token(t *testing.T, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	var out, notes bytes.Buffer
	err = tokenCommand(args, &out, &notes)
	return out.String(), notes.String(), err
}

func must(t *testing.T, args ...string) (stdout, stderr string) {
	t.Helper()
	stdout, stderr, err := token(t, args...)
	if err != nil {
		t.Fatalf("%q: %v", args, err)
	}
	return stdout, stderr
}

func TestParseTokens(t *testing.T) {
	hash := sha256.Sum256([]byte("test token"))
	entries, err := parseTokens([]byte(fmt.Sprintf("# comment\n\n%x client\n%X  Shotcaller on the MacBook # created 2026-12-24\n%x a#b # mine\n", hash, hash, hash)))
	want := []entry{{hash, "client", ""}, {hash, "Shotcaller on the MacBook", "2026-12-24"}, {hash, "a#b", ""}}
	if err != nil || !slices.Equal(entries, want) {
		t.Fatalf("%+v, %v", entries, err)
	}
	for _, invalid := range []string{"raw-token label", fmt.Sprintf("%x", hash), fmt.Sprintf("%x # created 2026-12-24", hash)} {
		if _, err := parseTokens([]byte(invalid)); err == nil {
			t.Errorf("accepted %q", invalid)
		} else if strings.Contains(err.Error(), "raw-token") {
			t.Errorf("the error shows the entry: %v", err)
		}
	}
}

func TestTokenLifecycle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "new", "tokens.txt")
	file := "--tokens-file=" + path
	out, notes := must(t, "create", "Shotcaller on the MacBook", file)
	secret := strings.TrimSpace(out)
	if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(secret) || strings.Contains(notes, secret) {
		t.Fatal("stdout is not just the token, or the notes repeat it")
	}
	hash := sha256.Sum256([]byte(secret))
	if !strings.Contains(notes, "token add 'Shotcaller on the MacBook' --hash "+hex.EncodeToString(hash[:])) {
		t.Errorf("no command for a second server: %s", notes)
	}
	server, err := openTokens(path)
	if err != nil || !slices.Contains(server.current(), hash) {
		t.Fatalf("the server does not know the token: %v", err)
	}
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", info.Mode())
	}

	// The same token on a second server, with the name after the option.
	second := filepath.Join(t.TempDir(), "tokens.txt")
	must(t, "add", "--tokens-file", second, "--hash", hex.EncodeToString(hash[:]), "맥북")
	if other, err := openTokens(second); err != nil || !slices.Contains(other.current(), hash) {
		t.Errorf("the second server does not know the token: %v", err)
	}

	list, _ := must(t, "list", file)
	if list != time.Now().Format(time.DateOnly)+"\tShotcaller on the MacBook\n" {
		t.Errorf("list: %q", list)
	}
	must(t, "revoke", file, "shotcaller on the macbook")
	if len(server.current()) != 0 {
		t.Error("a revoked token still works")
	}
	if _, err := openTokens(path); err != nil {
		t.Errorf("a server does not start with an empty file: %v", err)
	}
	if _, _, err := token(t, "revoke", file, "Shotcaller on the MacBook"); err == nil {
		t.Error("revoked a token that was not there")
	}
}

func TestTokenOutputFile(t *testing.T) {
	directory := t.TempDir()
	path, output := filepath.Join(directory, "tokens.txt"), filepath.Join(directory, "secret")
	out, notes := must(t, "create", "a", "--output", output, "--tokens-file", path)
	data, err := os.ReadFile(output)
	info, _ := os.Stat(output)
	if err != nil || len(strings.TrimSpace(string(data))) != 64 || info.Mode().Perm() != 0o600 ||
		strings.Contains(out+notes, strings.TrimSpace(string(data))) {
		t.Errorf("token file: %v, or the token was printed", err)
	}
	if _, _, err := token(t, "create", "b", "--output", output, "--tokens-file", path); err == nil {
		t.Error("replaced a file")
	}
	if _, _, err := token(t, "create", "a", "--output", output+"2", "--tokens-file", path); err == nil {
		t.Error("took a name twice")
	} else if _, err := os.Stat(output + "2"); err == nil {
		t.Error("a refused name left a token behind")
	}
}

func TestTokenRefuses(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tokens.txt")
	hash := strings.Repeat("ab", 32)
	before := "# mine\n" + hash + " client\n"
	if err := os.WriteFile(path, []byte(before), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"create", "client"}, {"create", "CLIENT"}, {"create", " "}, {"create", "a#b"}, {"create", "a\x1bb"},
		{"create", strings.Repeat("a", 65)}, {"create"}, {"create", "a", "--hash", hash},
		{"add", "a"}, {"add", "a", "--hash", "abc"}, {"add", "a", "--hash", hash}, {"add", "client", "--hash", strings.Repeat("cd", 32)},
		{"revoke", "other"}, {"list", "a"}, {"other"},
	} {
		if out, _, err := token(t, append(args, "--tokens-file", path)...); err == nil || out != "" {
			t.Errorf("accepted %q", args)
		}
	}
	if after, _ := os.ReadFile(path); string(after) != before {
		t.Errorf("the file changed: %q", after)
	}
	must(t, "create", "two", " words", "--tokens-file", path)
	if list, _ := must(t, "list", "--tokens-file", path); !strings.HasPrefix(list, "-\tclient\n") || !strings.HasSuffix(list, "\ttwo words\n") {
		t.Errorf("list: %q", list)
	}
	if after, _ := os.ReadFile(path); !strings.HasPrefix(string(after), before) {
		t.Errorf("other lines changed: %q", after)
	}
}

func TestTokensAtTheSameTime(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tokens.txt")
	var group sync.WaitGroup
	for i := 0; i < 20; i++ {
		group.Add(1)
		go func(name string) {
			defer group.Done()
			if err := addToken(path, name, sha256.Sum256([]byte(name))); err != nil {
				t.Error(err)
			}
		}(fmt.Sprint(i))
	}
	group.Wait()
	if server, err := openTokens(path); err != nil || len(server.current()) != 20 {
		t.Errorf("some are missing: %v", err)
	}
}

func TestBadChangeKeepsTokens(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tokens.txt")
	must(t, "create", "a", "--tokens-file", path)
	server, err := openTokens(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("nonsense"), 0o600); err != nil {
		t.Fatal(err)
	}
	if len(server.current()) != 1 {
		t.Error("a file that cannot be read locked everyone out")
	}
	os.Remove(path)
	if len(server.current()) != 1 {
		t.Error("a missing file locked everyone out")
	}
	must(t, "create", "b", "--tokens-file", path)
	if got := server.current(); len(got) != 1 {
		t.Errorf("%d tokens", len(got))
	}
	if _, err := openTokens(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Error("started without a file")
	}
}
