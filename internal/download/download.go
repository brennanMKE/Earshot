// Package download gets pinned files over HTTP. It continues a partial file where
// an earlier run stopped, and gives a file its name only when its hash is right.
package download

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"syscall"
	"time"
)

var (
	ErrOffline  = errors.New("the download server cannot be reached")
	ErrChecksum = errors.New("a downloaded file does not have the pinned size and SHA-256")
)

type Asset struct {
	Name   string `json:"name"`
	URL    string `json:"url"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

type Getter struct {
	Client *http.Client
	// How many attempts in a row may bring nothing, how long to wait after the
	// first of them, and how long a connection may bring nothing.
	Attempts int
	Pause    time.Duration
	Stall    time.Duration
}

var Default = Getter{Client: http.DefaultClient, Attempts: 5, Pause: time.Second, Stall: 30 * time.Second}

func partial(path string) string { return path + ".part" }

// Missing is how many bytes Get would still download. It reads the whole file.
func (a Asset) Missing(path string) int64 {
	if a.verify(path) == nil {
		return 0
	}
	if info, err := os.Stat(partial(path)); err == nil && info.Size() <= a.Size {
		return a.Size - info.Size()
	}
	return a.Size
}

func (a Asset) verify(path string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	if info, err := file.Stat(); err != nil || info.Size() != a.Size {
		return errors.Join(err, ErrChecksum)
	}
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return err
	}
	if hex.EncodeToString(hash.Sum(nil)) != a.SHA256 {
		return ErrChecksum
	}
	return nil
}

// Get makes sure that path holds the asset. progress may be nil. It gets the bytes
// that are still missing, which can go up when a partial file cannot be used.
func (g Getter) Get(ctx context.Context, a Asset, path string, progress func(missing int64)) error {
	if progress == nil {
		progress = func(int64) {}
	}
	if a.verify(path) == nil {
		progress(0)
		return nil
	}
	unlock, err := lock(ctx, path)
	if err != nil {
		return err
	}
	defer unlock()
	if a.verify(path) == nil { // another process was faster
		progress(0)
		return nil
	}
	for try := 0; ; try++ {
		if err := g.fill(ctx, a, partial(path), progress); err != nil {
			return err
		}
		err := a.verify(partial(path))
		if err == nil {
			return os.Rename(partial(path), path)
		}
		if err := os.Remove(partial(path)); err != nil {
			return err
		}
		// The partial file may have been damaged before this run.
		if !errors.Is(err, ErrChecksum) || try > 0 {
			return err
		}
	}
}

// lock waits until no other process downloads the same file, such as a server
// that starts while setup runs.
func lock(ctx context.Context, path string) (unlock func(), err error) {
	name := path + ".lock"
	for {
		file, err := os.OpenFile(name, os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			return nil, err
		}
		err = syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			// The one before may have removed the file that is now locked.
			mine, err1 := file.Stat()
			current, err2 := os.Stat(name)
			if err1 == nil && err2 == nil && os.SameFile(mine, current) {
				return func() {
					os.Remove(name)
					// Closing alone is not enough while a child process that is just starting has a copy.
					_ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
					file.Close()
				}, nil
			}
		}
		file.Close()
		if err != nil && !errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// fill downloads until the partial file has its full size.
func (g Getter) fill(ctx context.Context, a Asset, path string, progress func(int64)) error {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer file.Close()
	have, err := file.Seek(0, io.SeekEnd)
	if err != nil {
		return err
	}
	if have > a.Size {
		have = 0
	}
	failures := 0
	for have < a.Size {
		progress(a.Size - have)
		before := have
		var retry bool
		have, retry, err = g.attempt(ctx, a, file, have, progress)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err == nil {
			continue
		}
		if !retry {
			return err
		}
		if have > before {
			failures = 0
		}
		if failures++; failures >= g.Attempts {
			return fmt.Errorf("%w: %v", ErrOffline, err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(g.Pause << (failures - 1)):
		}
	}
	progress(0)
	return errors.Join(file.Truncate(a.Size), file.Sync())
}

// attempt makes one request. It returns the new size of the file, and whether
// another attempt could help after the error.
func (g Getter) attempt(ctx context.Context, a Asset, file *os.File, have int64, progress func(int64)) (int64, bool, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stalled := time.AfterFunc(g.Stall, cancel)
	defer stalled.Stop()

	request, err := http.NewRequestWithContext(ctx, http.MethodGet, a.URL, nil)
	if err != nil {
		return have, false, err
	}
	// Hugging Face links to signed addresses that expire. A fresh query avoids old ones.
	if strings.HasPrefix(a.URL, "https://huggingface.co/") {
		request.URL.RawQuery = fmt.Sprintf("download=true&earshot=%d", time.Now().UnixNano())
	}
	request.Header.Set("Accept-Encoding", "identity")
	if have > 0 {
		request.Header.Set("Range", fmt.Sprintf("bytes=%d-", have))
	}
	response, err := g.Client.Do(request)
	if err != nil {
		return have, true, err
	}
	defer response.Body.Close()
	switch {
	case response.StatusCode == http.StatusPartialContent && have > 0 &&
		strings.HasPrefix(response.Header.Get("Content-Range"), fmt.Sprintf("bytes %d-", have)):
	case response.StatusCode == http.StatusOK:
		have = 0
	case have > 0 && (response.StatusCode == http.StatusPartialContent || response.StatusCode == http.StatusRequestedRangeNotSatisfiable):
		// It cannot continue here, so start again without a range.
		return 0, true, fmt.Errorf("%s: HTTP %d for a partial download", a.Name, response.StatusCode)
	default:
		again := response.StatusCode >= 500 || response.StatusCode == http.StatusTooManyRequests || response.StatusCode == http.StatusRequestTimeout
		return have, again, fmt.Errorf("%s: HTTP %d", a.Name, response.StatusCode)
	}
	if err := file.Truncate(have); err != nil {
		return have, false, err
	}
	if _, err := file.Seek(have, io.SeekStart); err != nil {
		return have, false, err
	}
	progress(a.Size - have)
	buffer := make([]byte, 256<<10)
	for {
		n, readErr := response.Body.Read(buffer)
		stalled.Reset(g.Stall)
		if have+int64(n) > a.Size {
			return 0, false, ErrChecksum
		}
		if _, err := file.Write(buffer[:n]); err != nil {
			return have, false, err
		}
		if have += int64(n); n > 0 {
			progress(a.Size - have)
		}
		if readErr != nil {
			if have == a.Size {
				return have, false, nil
			}
			if readErr == io.EOF {
				readErr = io.ErrUnexpectedEOF
			}
			return have, true, readErr
		}
	}
}
