package mlx

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"earshot/internal/earshot"
)

// TestFakeWorker is the worker process of the other tests here. It speaks the
// protocol of worker.py: it takes as long as the audio says, and answers with
// the prompt.
func TestFakeWorker(t *testing.T) {
	if os.Getenv("EARSHOT_FAKE_WORKER") == "" {
		t.Skip("only a helper")
	}
	fmt.Println(`{"ready":true}`)
	input := bufio.NewReader(os.Stdin)
	for {
		line, err := input.ReadBytes('\n')
		if err != nil {
			os.Exit(0)
		}
		var header struct {
			Size   int
			Prompt string
		}
		if err := json.Unmarshal(line, &header); err != nil {
			os.Exit(1)
		}
		audio := make([]byte, header.Size)
		if _, err := io.ReadFull(input, audio); err != nil {
			os.Exit(1)
		}
		wait, err := time.ParseDuration(string(audio))
		if err != nil {
			os.Exit(1)
		}
		time.Sleep(wait)
		fmt.Printf("{\"text\":%q}\n", header.Prompt)
	}
}

func openFake(t *testing.T) *Engine {
	t.Helper()
	dir := t.TempDir()
	script := func(name, body string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0700); err != nil {
			t.Fatal(err)
		}
		return path
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("EARSHOT_FAKE_WORKER", "1")
	engine, err := Open(context.Background(), script("ffmpeg", "exec cat"),
		script("python", fmt.Sprintf("exec '%s' -test.run='^TestFakeWorker$'", binary)), "fake", dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(engine.Close)
	return engine
}

func ask(ctx context.Context, engine *Engine, wait, prompt string) (string, error) {
	result, err := engine.Transcribe(ctx, earshot.Input{Audio: []byte(wait), Prompt: prompt, MaxSeconds: 10})
	return result.Text, err
}

// cancelled starts a request, and cancels it during inference.
func cancelled(t *testing.T, engine *Engine, wait string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := ask(ctx, engine, wait, "late"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("cancelled request returned %v", err)
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("cancelling took %v", took)
	}
}

func TestCancelledRequestKeepsWorker(t *testing.T) {
	engine := openFake(t)
	first := engine.worker
	cancelled(t, engine, "600ms")
	text, err := ask(context.Background(), engine, "0s", "next")
	if err != nil || text != "next" {
		t.Fatalf("next request returned %q, %v", text, err)
	}
	if engine.worker != first {
		t.Fatal("the worker was replaced")
	}
}

func TestCancelledRequestCannotBlockForLong(t *testing.T) {
	engine := openFake(t)
	engine.linger = 100 * time.Millisecond
	first := engine.worker
	cancelled(t, engine, "1h")
	text, err := ask(context.Background(), engine, "0s", "next")
	if err != nil || text != "next" {
		t.Fatalf("next request returned %q, %v", text, err)
	}
	if engine.worker == first {
		t.Fatal("the stuck worker was kept")
	}
}

func TestCloseEndsCancelledRequest(t *testing.T) {
	engine := openFake(t)
	engine.linger = time.Hour
	cancelled(t, engine, "1h")
	start := time.Now()
	engine.Close()
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("closing took %v", took)
	}
	if _, err := ask(context.Background(), engine, "0s", "x"); err == nil {
		t.Fatal("a closed engine answered")
	}
}
