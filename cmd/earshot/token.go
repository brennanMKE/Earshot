package main

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"
)

const tokenUsage = `usage: earshot token create <name> [--output FILE]
       earshot token add <name> --hash <sha256>
       earshot token list
       earshot token revoke <name>
A name says what the token is for, and may have spaces. --tokens-file FILE uses another token file.`

// entry is one token in a token file, which holds only its hash.
type entry struct {
	hash    [sha256.Size]byte
	name    string
	created string // a date, or empty if the file does not say
}

const createdMark = "# created "

// parseEntry reads one line. ok is false for an empty line or a comment.
func parseEntry(line string) (e entry, ok bool, err error) {
	line = strings.TrimSpace(line)
	if line == "" || line[0] == '#' {
		return entry{}, false, nil
	}
	fields := strings.Fields(line)
	// A comment begins with a word that begins with #, so "a#b" is a name.
	for i, field := range fields {
		if field[0] != '#' {
			continue
		}
		date, _ := strings.CutPrefix(strings.Join(fields[i:], " "), createdMark)
		if _, err := time.Parse(time.DateOnly, date); err == nil {
			e.created = date
		}
		fields = fields[:i]
		break
	}
	if len(fields) < 2 {
		return entry{}, false, errors.New("invalid token entry")
	}
	if e.hash, err = parseHash(fields[0]); err != nil {
		return entry{}, false, err
	}
	e.name = strings.Join(fields[1:], " ")
	return e, true, nil
}

func parseHash(text string) (hash [sha256.Size]byte, err error) {
	if len(text) != sha256.Size*2 {
		return hash, errors.New("invalid SHA-256 hash")
	}
	if _, err := hex.Decode(hash[:], []byte(text)); err != nil {
		return hash, errors.New("invalid SHA-256 hash")
	}
	return hash, nil
}

func parseTokens(data []byte) ([]entry, error) {
	var entries []entry
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for line := 1; scanner.Scan(); line++ {
		e, ok, err := parseEntry(scanner.Text())
		if err != nil {
			return nil, fmt.Errorf("%w on line %d", err, line)
		}
		if ok {
			entries = append(entries, e)
		}
	}
	return entries, scanner.Err()
}

// tokenFile gives the hashes in a file, and reads it again when it has changed,
// so that a new token works and a revoked one stops without a restart.
type tokenFile struct {
	path string

	mu     sync.Mutex
	info   os.FileInfo // of the file as it was last read; nil if it was missing
	hashes [][sha256.Size]byte
}

func openTokens(path string) (*tokenFile, error) {
	if path == "" {
		return nil, errors.New("set EARSHOT_TOKENS_FILE or pass --tokens-file")
	}
	f := &tokenFile{path: path}
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("open token file: %w", err)
	}
	if err := f.read(info); err != nil {
		return nil, err
	}
	if len(f.hashes) == 0 {
		logger.Warn("the token file has no entries, so every request is refused; use earshot token create")
	}
	return f, nil
}

func (f *tokenFile) read(info os.FileInfo) error {
	f.info = info
	data, err := os.ReadFile(f.path)
	if err != nil {
		return fmt.Errorf("read token file: %w", err)
	}
	entries, err := parseTokens(data)
	if err != nil {
		return fmt.Errorf("read token file: %w", err)
	}
	f.hashes = nil
	for _, e := range entries {
		f.hashes = append(f.hashes, e.hash)
	}
	return nil
}

// current returns the hashes that count now. If the file cannot be used, those
// from before stay, and the log says so once.
func (f *tokenFile) current() [][sha256.Size]byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	info, err := os.Stat(f.path)
	if err != nil {
		if f.info != nil {
			logger.Error("token file not readable, so the tokens from before still work", "error", err)
			f.info = nil
		}
		return f.hashes
	}
	if f.info != nil && os.SameFile(info, f.info) && info.ModTime().Equal(f.info.ModTime()) && info.Size() == f.info.Size() {
		return f.hashes
	}
	if err := f.read(info); err != nil {
		logger.Error("changed token file not used, so the tokens from before still work", "error", err)
	} else {
		logger.Info("token file read again", "tokens", len(f.hashes))
	}
	return f.hashes
}

func tokenCommand(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprintln(stderr, tokenUsage)
		return nil
	}
	action := args[0]
	flags := flag.NewFlagSet("token "+action, flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { fmt.Fprintln(stderr, tokenUsage) }
	path := flags.String("tokens-file", os.Getenv("EARSHOT_TOKENS_FILE"), "token file")
	output := flags.String("output", "", "new file for the token")
	hashText := flags.String("hash", "", "SHA-256 hash of the token")
	// Options may stand before or after the name.
	var names []string
	for rest := args[1:]; ; {
		if err := flags.Parse(rest); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil
			}
			return err
		}
		if flags.NArg() == 0 {
			break
		}
		names, rest = append(names, flags.Arg(0)), flags.Args()[1:]
	}
	name := strings.Join(strings.Fields(strings.Join(names, " ")), " ")
	if (name == "") != (action == "list") || (*output != "" && action != "create") || (*hashText != "") != (action == "add") {
		return errors.New(tokenUsage)
	}
	if *path == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		*path = filepath.Join(home, "Library", "Application Support", "Earshot", "tokens.txt")
	}

	switch action {
	case "list":
		return listTokens(*path, stdout, stderr)
	case "revoke":
		if err := revokeToken(*path, name); err != nil {
			return err
		}
		fmt.Fprintf(stderr, "Revoked %q in %s. A running server refuses it from now on.\n", name, *path)
		return nil
	case "add":
		hash, err := parseHash(*hashText)
		if err != nil {
			return err
		}
		if err := addToken(*path, name, hash); err != nil {
			return err
		}
		fmt.Fprintf(stderr, "Added %q to %s. A running server accepts it from now on.\n", name, *path)
		return nil
	case "create":
		return createToken(*path, name, *output, stdout, stderr)
	}
	return errors.New(tokenUsage)
}

func createToken(path, name, output string, stdout, stderr io.Writer) error {
	var secret [32]byte
	if _, err := rand.Read(secret[:]); err != nil {
		return err
	}
	token := hex.EncodeToString(secret[:])
	hash := sha256.Sum256([]byte(token))
	if output != "" {
		// Before the token counts, so that a failure leaves nothing behind.
		file, err := os.OpenFile(output, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return err
		}
		_, err = file.WriteString(token + "\n")
		if err = errors.Join(err, file.Close()); err == nil {
			err = addToken(path, name, hash)
		}
		if err != nil {
			os.Remove(output)
			return err
		}
	} else if err := addToken(path, name, hash); err != nil {
		return err
	}
	fmt.Fprintf(stderr, "Created %q in %s. A running server accepts it from now on.\n", name, path)
	if output != "" {
		fmt.Fprintf(stderr, "The token is in %s.\n", output)
	} else {
		fmt.Fprintln(stderr, "This is the token. It is not shown again:")
		if _, err := fmt.Fprintln(stdout, token); err != nil {
			return err
		}
	}
	fmt.Fprintf(stderr, "To use the same token with another server, run this there:\n  earshot token add %s --hash %x\n", shellQuote(name), hash)
	return nil
}

func shellQuote(text string) string {
	return "'" + strings.ReplaceAll(text, "'", `'\''`) + "'"
}

func listTokens(path string, stdout, stderr io.Writer) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	entries, err := parseTokens(data)
	if err != nil {
		return err
	}
	if len(entries) == 0 {
		fmt.Fprintln(stderr, "There are no tokens in "+path+".")
	}
	for _, e := range entries {
		created := e.created
		if created == "" {
			created = "-"
		}
		fmt.Fprintf(stdout, "%s\t%s\n", created, e.name)
	}
	return nil
}

func addToken(path, name string, hash [sha256.Size]byte) error {
	if name != strings.Join(strings.Fields(name), " ") || name == "" || !utf8.ValidString(name) || utf8.RuneCountInString(name) > 64 ||
		strings.ContainsFunc(name, func(r rune) bool { return r == '#' || !unicode.IsPrint(r) }) {
		return errors.New("a name needs 1 to 64 printable characters, without # or extra spaces")
	}
	return changeTokens(path, true, func(lines []string, entries []entry) ([]string, error) {
		for _, e := range entries {
			if strings.EqualFold(e.name, name) {
				return nil, fmt.Errorf("there is already a token named %s; revoke it first, or choose another name", strconv.Quote(e.name))
			}
			if e.hash == hash {
				return nil, fmt.Errorf("that token is already here, as %s", strconv.Quote(e.name))
			}
		}
		return append(lines, fmt.Sprintf("%x %s %s%s", hash, name, createdMark, time.Now().Format(time.DateOnly))), nil
	})
}

func revokeToken(path, name string) error {
	return changeTokens(path, false, func(lines []string, _ []entry) ([]string, error) {
		kept := make([]string, 0, len(lines))
		for _, line := range lines {
			if e, ok, _ := parseEntry(line); !ok || !strings.EqualFold(e.name, name) {
				kept = append(kept, line)
			}
		}
		if len(kept) == len(lines) {
			return nil, fmt.Errorf("there is no token named %s; see earshot token list", strconv.Quote(name))
		}
		return kept, nil
	})
}

// changeTokens replaces the file in one step, so that a server never reads half
// of it, and keeps every line that change does not touch.
func changeTokens(path string, create bool, change func(lines []string, entries []entry) ([]string, error)) error {
	if target, err := filepath.EvalSymlinks(path); err == nil {
		path = target // replace the file, not the link to it
	}
	directory := filepath.Dir(path)
	if create {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			return err
		}
	}
	lock, err := os.Open(directory)
	if err != nil {
		return err
	}
	defer lock.Close() // which also unlocks it
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	data, err := os.ReadFile(path)
	if err != nil && !(create && errors.Is(err, os.ErrNotExist)) {
		return err
	}
	entries, err := parseTokens(data)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	var lines []string
	if text := strings.TrimRight(string(data), "\n"); text != "" {
		lines = strings.Split(text, "\n")
	}
	if lines, err = change(lines, entries); err != nil {
		return err
	}
	text := ""
	if len(lines) > 0 {
		text = strings.Join(lines, "\n") + "\n"
	}
	temporary, err := os.CreateTemp(directory, ".tokens-*") // mode 0600
	if err != nil {
		return err
	}
	defer os.Remove(temporary.Name())
	_, err = temporary.WriteString(text)
	if err = errors.Join(err, temporary.Sync(), temporary.Close()); err != nil {
		return err
	}
	return os.Rename(temporary.Name(), path)
}
