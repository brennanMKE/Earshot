package download

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

var body = bytes.Repeat([]byte("pinned "), 100_000)

func setup(t *testing.T, handler http.HandlerFunc) (Getter, Asset, string) {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	hash := sha256.Sum256(body)
	return Getter{Client: server.Client(), Attempts: 3, Pause: time.Millisecond, Stall: 200 * time.Millisecond},
		Asset{Name: "file", URL: server.URL, Size: int64(len(body)), SHA256: hex.EncodeToString(hash[:])},
		filepath.Join(t.TempDir(), "file")
}

func serve(w http.ResponseWriter, r *http.Request) {
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(body))
}

func check(t *testing.T, path string) {
	t.Helper()
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, body) {
		t.Fatalf("wrong file: %d bytes, %v", len(got), err)
	}
	if _, err := os.Stat(partial(path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the partial file remains: %v", err)
	}
}

func TestContinuesWhereItStopped(t *testing.T) {
	var ranges []string
	getter, asset, path := setup(t, func(w http.ResponseWriter, r *http.Request) {
		ranges = append(ranges, r.Header.Get("Range"))
		serve(w, r)
	})
	if err := os.WriteFile(partial(path), body[:300_000], 0o600); err != nil {
		t.Fatal(err)
	}
	if missing := asset.Missing(path); missing != 400_000 {
		t.Fatalf("missing %d", missing)
	}
	var first, last int64 = -1, -1
	if err := getter.Get(context.Background(), asset, path, func(missing int64) {
		if first < 0 {
			first = missing
		}
		last = missing
	}); err != nil {
		t.Fatal(err)
	}
	check(t, path)
	if len(ranges) != 1 || ranges[0] != "bytes=300000-" || first != 400_000 || last != 0 {
		t.Fatalf("ranges %q, progress %d to %d", ranges, first, last)
	}
	if asset.Missing(path) != 0 || getter.Get(context.Background(), asset, path, nil) != nil || len(ranges) != 1 {
		t.Fatal("a complete file was downloaded again")
	}
}

func TestUnusablePartialFiles(t *testing.T) {
	for name, handler := range map[string]http.HandlerFunc{
		"ranges":    serve,
		"no ranges": func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(body) },
		"refused": func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Range") != "" {
				w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
				return
			}
			serve(w, r)
		},
	} {
		for kind, part := range map[string][]byte{
			"damaged": bytes.Repeat([]byte("x"), 300_000), "too long": append(bytes.Clone(body), 'x'),
			"complete": body, "complete but damaged": bytes.Repeat([]byte("x"), len(body)),
		} {
			t.Run(name+"/"+kind, func(t *testing.T) {
				getter, asset, path := setup(t, handler)
				if err := os.WriteFile(partial(path), part, 0o600); err != nil {
					t.Fatal(err)
				}
				if err := getter.Get(context.Background(), asset, path, nil); err != nil {
					t.Fatal(err)
				}
				check(t, path)
			})
		}
	}
}

func TestBrokenConnections(t *testing.T) {
	var requests atomic.Int32
	getter, asset, path := setup(t, func(w http.ResponseWriter, r *http.Request) {
		switch requests.Add(1) {
		case 1:
			w.WriteHeader(http.StatusBadGateway)
		case 2: // ends early
			w.Header().Set("Content-Length", "700000")
			_, _ = w.Write(body[:100_000])
		case 3: // brings nothing more
			w.Header().Set("Content-Range", "bytes 100000-699999/700000")
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(body[100_000:200_000])
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		default:
			serve(w, r)
		}
	})
	if err := getter.Get(context.Background(), asset, path, nil); err != nil {
		t.Fatal(err)
	}
	check(t, path)
	if requests.Load() != 4 {
		t.Fatalf("%d requests", requests.Load())
	}
}

func TestTwoAtOnce(t *testing.T) {
	var requests atomic.Int32
	getter, asset, path := setup(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		time.Sleep(50 * time.Millisecond)
		serve(w, r)
	})
	results := make(chan error, 4)
	for range 4 {
		go func() { results <- getter.Get(context.Background(), asset, path, nil) }()
	}
	for range 4 {
		if err := <-results; err != nil {
			t.Error(err)
		}
	}
	check(t, path)
	if requests.Load() != 1 {
		t.Errorf("%d requests", requests.Load())
	}
}

func TestFailures(t *testing.T) {
	var requests atomic.Int32
	getter, asset, path := setup(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if strings.HasSuffix(r.URL.Path, "missing") {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(bytes.Repeat([]byte("x"), len(body)))
	})
	if err := getter.Get(context.Background(), asset, path, nil); !errors.Is(err, ErrChecksum) {
		t.Errorf("wrong content: %v", err)
	}
	if entries, _ := os.ReadDir(filepath.Dir(path)); len(entries) != 0 {
		t.Errorf("wrong content was kept: %v", entries)
	}
	requests.Store(0)
	missing := asset
	missing.URL += "/missing"
	if err := getter.Get(context.Background(), missing, path, nil); err == nil || errors.Is(err, ErrOffline) || requests.Load() != 1 {
		t.Errorf("not found: %v after %d requests", err, requests.Load())
	}
	offline := asset
	offline.URL = "http://127.0.0.1:1/"
	if err := getter.Get(context.Background(), offline, path, nil); !errors.Is(err, ErrOffline) {
		t.Errorf("offline: %v", err)
	}
}

func TestCancelKeepsPartialFile(t *testing.T) {
	getter, asset, path := setup(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "700000")
		_, _ = w.Write(body[:300_000])
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	getter.Stall = time.Minute
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	err := getter.Get(ctx, asset, path, func(missing int64) {
		if missing == 400_000 {
			cancel()
		}
	})
	if !errors.Is(err, context.Canceled) || asset.Missing(path) != 400_000 {
		t.Fatalf("%v, missing %d", err, asset.Missing(path))
	}
}
