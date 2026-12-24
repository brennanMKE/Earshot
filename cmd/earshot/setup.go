package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"earshot/internal/download"
	"earshot/internal/mlx"
)

const (
	setupUsage = `usage: earshot setup [--plan] [--json] [--addr HOST:PORT]
       earshot setup --remove [--model] [--tokens] [--json]
Installs or updates Earshot for this user, with everything it needs, and starts it.
--plan only says what is still to download.
--remove stops Earshot and removes it. The model and the tokens stay without --model and --tokens.`

	serviceLabel   = "local.earshot.server"
	defaultAddress = "127.0.0.1:8090"
)

// errReported ends the program without another message.
var errReported = errors.New("already reported")

// problem is an error with a code that clients rely on; see docs/setup.md.
type problem struct{ code, message string }

func (p *problem) Error() string { return p.message }

func classify(err error) *problem {
	var known *problem
	switch {
	case errors.As(err, &known):
		return known
	case errors.Is(err, context.Canceled):
		return &problem{"cancelled", "Setup was stopped. Run it again to continue."}
	case errors.Is(err, download.ErrOffline):
		return &problem{"offline", "The download stopped: " + err.Error() + ". Check the internet connection and try again."}
	case errors.Is(err, download.ErrChecksum):
		return &problem{"checksum", "A downloaded file was damaged or changed, so it was not used: " + err.Error() + "."}
	case errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT):
		return &problem{"disk_full", "There is not enough free disk space."}
	}
	return &problem{"failed", "Setup failed: " + err.Error()}
}

type step struct {
	ID    string `json:"id"`
	Bytes int64  `json:"bytes"`
}

// reporter tells a program or a person how setup is going.
type reporter struct {
	out  io.Writer
	json bool
	gone func() // called when nobody reads the output any more
	last time.Time
}

func (r *reporter) event(value any, text string) {
	line := []byte(text)
	if r.json {
		line, _ = json.Marshal(value)
	}
	if _, err := r.out.Write(append(line, '\n')); err != nil && r.gone != nil {
		r.gone()
	}
}

func (r *reporter) plan(steps []step) {
	text := "To download:"
	for _, s := range steps {
		if s.Bytes > 0 {
			text += fmt.Sprintf(" %s %.1f MB", s.ID, float64(s.Bytes)/1e6)
		}
	}
	if text == "To download:" {
		text = "Nothing to download."
	}
	r.event(struct {
		Event string `json:"event"`
		Steps []step `json:"steps"`
	}{"plan", steps}, text)
}

func (r *reporter) progress(id string, done, total int64) {
	pause := 250 * time.Millisecond
	if !r.json {
		pause = 5 * time.Second
	}
	if done != 0 && done != total && time.Since(r.last) < pause {
		return
	}
	r.last = time.Now()
	text := id
	if total > 0 {
		text = fmt.Sprintf("%s: %.1f of %.1f MB", id, float64(done)/1e6, float64(total)/1e6)
	}
	r.event(struct {
		Event string `json:"event"`
		Step  string `json:"step"`
		Done  int64  `json:"done"`
		Total int64  `json:"total"`
	}{"progress", id, done, total}, text)
}

func (r *reporter) done(url, version string) {
	text := "Earshot " + version + " is ready at " + url
	if url == "" {
		text = "Earshot is removed."
	}
	r.event(struct {
		Event   string `json:"event"`
		URL     string `json:"url,omitempty"`
		Version string `json:"version,omitempty"`
	}{"done", url, version}, text)
}

func (r *reporter) fail(p *problem) {
	r.event(struct {
		Event   string `json:"event"`
		Code    string `json:"code"`
		Message string `json:"message"`
	}{"error", p.code, p.message}, "Error: "+p.message)
}

// installer has everything that setup touches, so that tests can replace it.
type installer struct {
	home      string
	program   string // the file to install
	version   string
	launchctl string
	domain    string
	address   string // empty: keep the installed one, or use the default
	runtime   mlx.Runtime
	model     []download.Asset
	getter    download.Getter
	patience  time.Duration // for the server to answer after its start
	report    *reporter
}

func setupCommand(args []string) error {
	flags := flag.NewFlagSet("setup", flag.ContinueOnError)
	flags.Usage = func() { fmt.Fprintln(os.Stderr, setupUsage) }
	asJSON := flags.Bool("json", false, "")
	planOnly := flags.Bool("plan", false, "")
	address := flags.String("addr", "", "")
	remove := flags.Bool("remove", false, "")
	withModel := flags.Bool("model", false, "")
	withTokens := flags.Bool("tokens", false, "")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() > 0 || (*remove && (*planOnly || *address != "")) || (!*remove && (*withModel || *withTokens)) {
		return errors.New(setupUsage)
	}
	if *address != "" {
		if _, port, err := net.SplitHostPort(*address); err != nil || port == "" || port == "0" {
			return errors.New("invalid address; use for example " + defaultAddress)
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	// When the reader of the output is gone, writing must not end this program
	// in the middle of a change. It then stops like after SIGTERM.
	signal.Notify(make(chan os.Signal, 1), syscall.SIGPIPE)
	report := &reporter{out: os.Stdout, json: *asJSON, gone: stop}
	err := func() error {
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		program, err := os.Executable()
		if err != nil {
			return err
		}
		if program, err = filepath.EvalSymlinks(program); err != nil {
			return err
		}
		if !*remove {
			if err := supported(); err != nil {
				return err
			}
		}
		s := &installer{
			home: home, program: program, version: version, launchctl: "/bin/launchctl",
			domain: "gui/" + strconv.Itoa(os.Getuid()), address: *address,
			runtime: mlx.PinnedRuntime(), model: mlx.ModelFiles, getter: download.Default,
			patience: 150 * time.Second, report: report,
		}
		if *remove {
			return s.remove(ctx, *withModel, *withTokens)
		}
		return s.install(ctx, *planOnly)
	}()
	if err != nil {
		report.fail(classify(err))
		return errReported
	}
	return nil
}

func supported() error {
	system, err := syscall.Sysctl("kern.osproductversion")
	major, _, _ := strings.Cut(system, ".")
	number, _ := strconv.Atoi(major)
	if err != nil || runtime.GOARCH != "arm64" || number < mlx.RuntimeMinimumMacOS {
		return &problem{"unsupported", fmt.Sprintf("Earshot needs a Mac with Apple silicon and macOS %d or later.", mlx.RuntimeMinimumMacOS)}
	}
	return nil
}

func (s *installer) app(names ...string) string {
	return filepath.Join(append([]string{s.home, "Library", "Application Support", "Earshot"}, names...)...)
}
func (s *installer) logs() string    { return filepath.Join(s.home, "Library", "Logs", "earshot") }
func (s *installer) binary() string  { return s.app("bin", "earshot") }
func (s *installer) service() string { return s.domain + "/" + serviceLabel }
func (s *installer) plist() string {
	return filepath.Join(s.home, "Library", "LaunchAgents", serviceLabel+".plist")
}
func (s *installer) archive(a download.Asset) string { return s.app("downloads", a.SHA256) }

// lock keeps two setups apart.
func (s *installer) lock() (unlock func(), err error) {
	if err := os.MkdirAll(s.app(), 0o700); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(s.app("setup.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		file.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, &problem{"busy", "Another setup of Earshot is running."}
		}
		return nil, err
	}
	return func() {
		// Closing alone is not enough while a child process that is just starting has a copy.
		_ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
		file.Close()
	}, nil
}

func (s *installer) install(ctx context.Context, planOnly bool) error {
	if !planOnly {
		unlock, err := s.lock()
		if err != nil {
			return err
		}
		defer unlock()
	}
	job, err := s.readJob()
	if err != nil {
		return err
	}
	loaded := s.loaded()
	address := s.address
	if address == "" {
		address = option(job.arguments(), "--addr", defaultAddress)
	}
	url := localURL(address)

	if installed := s.installedVersion(ctx); newer(installed, s.version) {
		if planOnly {
			s.report.plan([]step{{"start", 0}})
			return nil
		}
		return s.keepNewer(ctx, installed, localURL(option(job.arguments(), "--addr", defaultAddress)), loaded)
	}
	if !loaded && occupied(url) {
		return portInUse(address)
	}

	modelRoot := option(job.arguments(), "--model-dir", filepath.Join(s.home, ".cache", "earshot", "models"))
	modelPath := func(a download.Asset) string { return filepath.Join(modelRoot, mlx.DefaultModel, a.Name) }
	runtimeDir := s.app("runtime", s.runtime.ID)
	_, missing := os.Stat(runtimeDir)
	var steps []step
	add := func(id string, assets []download.Asset, path func(download.Asset) string) {
		total := int64(0)
		for _, a := range assets {
			total += a.Missing(path(a))
		}
		if total > 0 {
			steps = append(steps, step{id, total})
		}
	}
	if missing != nil {
		add("python", []download.Asset{s.runtime.Python}, s.archive)
		add("packages", s.runtime.Packages, s.archive)
	}
	add("model", s.model, modelPath)
	steps = append(steps, step{"start", 0})
	s.report.plan(steps)
	if planOnly {
		return nil
	}
	if err := s.checkDisk(steps, missing != nil); err != nil {
		return err
	}

	planned := func(id string) int64 {
		for _, s := range steps {
			if s.ID == id {
				return s.Bytes
			}
		}
		return 0
	}
	if missing != nil {
		if err := s.download(ctx, "python", planned("python"), []download.Asset{s.runtime.Python}, s.archive); err != nil {
			return err
		}
		if err := s.download(ctx, "packages", planned("packages"), s.runtime.Packages, s.archive); err != nil {
			return err
		}
		if err := s.runtime.Unpack(s.archive, runtimeDir); err != nil {
			return err
		}
	}
	if err := s.download(ctx, "model", planned("model"), s.model, modelPath); err != nil {
		return err
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	s.report.progress("start", 0, 0)
	plist, err := s.newJob(job, address, mlx.RuntimePython(runtimeDir), modelRoot)
	if err != nil {
		return err
	}
	if err := s.start(ctx, plist, address, loaded); err != nil {
		return err
	}
	s.tidy(runtimeDir)
	s.report.done(url, s.version)
	return nil
}

func (s *installer) download(ctx context.Context, id string, total int64, assets []download.Asset, path func(download.Asset) string) error {
	if total == 0 {
		return ctx.Err()
	}
	left := make([]int64, len(assets))
	for i, a := range assets {
		left[i] = a.Missing(path(a))
	}
	for i, a := range assets {
		if err := os.MkdirAll(filepath.Dir(path(a)), 0o700); err != nil {
			return err
		}
		err := s.getter.Get(ctx, a, path(a), func(missing int64) {
			left[i] = missing
			sum := int64(0)
			for _, n := range left {
				sum += n
			}
			total = max(total, sum) // a partial file was not usable
			s.report.progress(id, total-sum, total)
		})
		if err != nil {
			return fmt.Errorf("%s: %w", a.Name, err)
		}
	}
	return nil
}

func (s *installer) checkDisk(steps []step, unpack bool) error {
	need := int64(200 << 20) // to leave the Mac some room
	for _, s := range steps {
		need += s.Bytes
	}
	if unpack {
		need += 300 << 20
	}
	var disk syscall.Statfs_t
	if err := syscall.Statfs(s.home, &disk); err != nil {
		return nil // then a full disk shows later
	}
	if free := int64(disk.Bavail) * int64(disk.Bsize); free < need {
		return &problem{"disk_full", fmt.Sprintf("Earshot needs %.1f GB of free disk space, and there is %.1f GB.", float64(need)/1e9, float64(free)/1e9)}
	}
	return nil
}

// job is the content of the installed LaunchAgent, or nil.
type job map[string]any

func (j job) arguments() []string {
	var arguments []string
	list, _ := j["ProgramArguments"].([]any)
	for _, value := range list {
		text, _ := value.(string)
		arguments = append(arguments, text)
	}
	return arguments
}

func (s *installer) readJob() (job, error) {
	if _, err := os.Stat(s.plist()); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	data, err := exec.Command("/usr/bin/plutil", "-convert", "json", "-o", "-", s.plist()).Output()
	if err != nil {
		return nil, fmt.Errorf("cannot read %s: %w", s.plist(), err)
	}
	var j job
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	return j, decoder.Decode(&j)
}

func option(arguments []string, name, fallback string) string {
	for i, argument := range arguments {
		if argument == name && i+1 < len(arguments) {
			return arguments[i+1]
		}
		if value, ok := strings.CutPrefix(argument, name+"="); ok {
			return value
		}
	}
	return fallback
}

func setOption(arguments []string, name, value string) []string {
	for i, argument := range arguments {
		if argument == name && i+1 < len(arguments) {
			arguments[i+1] = value
			return arguments
		}
		if strings.HasPrefix(argument, name+"=") {
			arguments[i] = name + "=" + value
			return arguments
		}
	}
	return append(arguments, name, value)
}

// newJob keeps the settings of an earlier install, such as its address, its tokens
// and what it announces, and changes only what this setup brings.
func (s *installer) newJob(old job, address, python, modelRoot string) ([]byte, error) {
	arguments := old.arguments()
	if len(arguments) < 2 || arguments[1] != "serve" {
		arguments = []string{"", "serve"}
		for _, path := range []string{"/opt/homebrew/bin/ffmpeg", "/usr/local/bin/ffmpeg"} {
			if _, err := os.Stat(path); err == nil {
				arguments = append(arguments, "--ffmpeg", path)
				break
			}
		}
	}
	arguments[0] = s.binary()
	arguments = setOption(arguments, "--addr", address)
	arguments = setOption(arguments, "--tokens-file", option(arguments, "--tokens-file", s.app("tokens.txt")))
	arguments = setOption(arguments, "--model-dir", modelRoot)
	arguments = setOption(arguments, "--python", python)
	j := job{
		"KeepAlive": true, "ThrottleInterval": 10, "ExitTimeOut": 35,
		"StandardOutPath":   filepath.Join(s.logs(), "stdout.log"),
		"StandardErrorPath": filepath.Join(s.logs(), "stderr.log"),
	}
	for key, value := range old {
		j[key] = value
	}
	j["Label"], j["ProgramArguments"], j["WorkingDirectory"] = serviceLabel, arguments, s.app()
	data, err := json.Marshal(j)
	if err != nil {
		return nil, err
	}
	convert := exec.Command("/usr/bin/plutil", "-convert", "xml1", "-o", "-", "-")
	convert.Stdin = bytes.NewReader(data)
	return convert.Output()
}

// start switches to the new version. If that does not work, or ctx ends, the
// install from before comes back.
func (s *installer) start(ctx context.Context, plist []byte, address string, loaded bool) (err error) {
	url := localURL(address)
	oldPlist, oldErr := os.ReadFile(s.plist())
	if oldErr != nil && !errors.Is(oldErr, os.ErrNotExist) {
		return oldErr
	}
	sameProgram := sameFile(s.program, s.binary())
	if loaded && sameProgram && bytes.Equal(plist, oldPlist) && s.healthy(url) == s.version {
		return nil
	}
	for _, dir := range []string{s.logs(), filepath.Dir(s.plist()), s.app("bin")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	tokens := option(plistArguments(plist), "--tokens-file", s.app("tokens.txt"))
	if file, err := os.OpenFile(tokens, os.O_CREATE|os.O_RDONLY, 0o600); err != nil {
		return err
	} else {
		file.Close()
	}
	staged, backup := s.binary()+".new", s.binary()+".old"
	defer os.Remove(staged)
	if !sameProgram {
		if err := copyFile(s.program, staged); err != nil {
			return err
		}
	}
	os.Remove(backup)
	hadProgram := os.Link(s.binary(), backup) == nil
	defer os.Remove(backup)
	if ctx.Err() != nil {
		return ctx.Err()
	}

	defer func() {
		if err == nil {
			return
		}
		s.stop()
		var restored error
		if hadProgram {
			restored = os.Rename(backup, s.binary())
		} else {
			restored = os.Remove(s.binary())
		}
		if oldErr == nil {
			restored = errors.Join(restored, replaceFile(s.plist(), oldPlist))
		} else {
			restored = errors.Join(restored, os.Remove(s.plist()))
		}
		if loaded {
			restored = errors.Join(restored, s.bootstrap(context.Background()))
		}
		if restored != nil && loaded {
			err = fmt.Errorf("%w; the version from before could not be started again: %v", err, restored)
		}
	}()
	if loaded {
		if err := s.stop(); err != nil {
			return err
		}
		if occupied(url) {
			return portInUse(address)
		}
	}
	if !sameProgram {
		if err := os.Rename(staged, s.binary()); err != nil {
			return err
		}
	}
	if err := replaceFile(s.plist(), plist); err != nil {
		return err
	}
	if err := s.bootstrap(ctx); err != nil {
		return err
	}
	return s.wait(ctx, url, s.version)
}

func plistArguments(plist []byte) []string {
	convert := exec.Command("/usr/bin/plutil", "-convert", "json", "-o", "-", "-")
	convert.Stdin = bytes.NewReader(plist)
	data, _ := convert.Output()
	var j job
	_ = json.Unmarshal(data, &j)
	return j.arguments()
}

// keepNewer never replaces a newer version, but makes sure that it runs.
func (s *installer) keepNewer(ctx context.Context, installed, url string, loaded bool) error {
	s.report.plan([]step{{"start", 0}})
	running := s.healthy(url)
	if running == "" {
		s.report.progress("start", 0, 0)
		var err error
		if !loaded {
			err = s.bootstrap(ctx)
		}
		if err == nil {
			err = s.wait(ctx, url, "")
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			return &problem{"newer_installed", fmt.Sprintf("Earshot %s is installed, which is newer than %s, but it does not start: %v", installed, s.version, err)}
		}
		running = s.healthy(url)
	}
	s.report.done(url, running)
	return nil
}

func (s *installer) loaded() bool {
	return exec.Command(s.launchctl, "print", s.service()).Run() == nil
}

func (s *installer) stop() error {
	output, err := exec.Command(s.launchctl, "bootout", s.service()).CombinedOutput()
	// The server may finish a request first.
	for end := time.Now().Add(40 * time.Second); s.loaded(); time.Sleep(100 * time.Millisecond) {
		if time.Now().After(end) {
			return fmt.Errorf("the installed service does not stop: %v %s", err, bytes.TrimSpace(output))
		}
	}
	return nil
}

func (s *installer) bootstrap(ctx context.Context) error {
	for attempt := 1; ; attempt++ {
		output, err := exec.Command(s.launchctl, "bootstrap", s.domain, s.plist()).CombinedOutput()
		if err == nil {
			return nil
		}
		if attempt == 12 {
			return fmt.Errorf("macOS did not start the service. It needs a person who is logged in on this Mac, and Earshot must be allowed under Login Items in System Settings: %s", bytes.TrimSpace(output))
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

var runs = regexp.MustCompile(`(?m)^\s*runs = (\d+)$`)

// wait returns when the server answers, with the given version if there is one.
func (s *installer) wait(ctx context.Context, url, version string) error {
	log := filepath.Join(s.logs(), "stderr.log")
	for end := time.Now().Add(s.patience); ; {
		if running := s.healthy(url); running != "" && (version == "" || running == version) {
			return nil
		}
		if time.Now().After(end) {
			return fmt.Errorf("the server does not answer; see %s", log)
		}
		output, _ := exec.Command(s.launchctl, "print", s.service()).Output()
		if match := runs.FindSubmatch(output); match != nil {
			if n, _ := strconv.Atoi(string(match[1])); n >= 4 {
				return fmt.Errorf("the server ends right after its start; see %s", log)
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// healthy returns the version of the server that answers, or nothing.
func (s *installer) healthy(url string) string {
	client := http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}} // and no proxy
	response, err := client.Get(url + "/healthz")
	if err != nil {
		return ""
	}
	defer response.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(response.Body, 200))
	running, ok := strings.CutPrefix(strings.TrimSpace(string(body)), "ok ")
	if response.StatusCode != http.StatusOK || !ok {
		return ""
	}
	return running
}

// localURL is how programs on this Mac reach a listen address.
func localURL(address string) string {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return "http://" + address
	}
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port)
}

func occupied(url string) bool {
	connection, err := net.DialTimeout("tcp", strings.TrimPrefix(url, "http://"), 2*time.Second)
	if err != nil {
		return false
	}
	connection.Close()
	return true
}

func portInUse(address string) error {
	return &problem{"port_in_use", "Another program on this Mac already uses " + address + "."}
}

func (s *installer) installedVersion(ctx context.Context) string {
	if _, err := os.Stat(s.binary()); err != nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	// Versions before 0.2 do not know this command, and are older than any that does.
	output, err := exec.CommandContext(ctx, s.binary(), "version").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(output))
}

var versionPattern = regexp.MustCompile(`^(\d+)\.(\d+)\.(\d+)(-.+)?$`)

// newer compares versions. One with a suffix, such as -dev, is older than one without.
func newer(a, b string) bool {
	parse := func(text string) []int {
		match := versionPattern.FindStringSubmatch(text)
		if match == nil {
			return nil
		}
		numbers := make([]int, 4)
		for i := range 3 {
			numbers[i], _ = strconv.Atoi(match[i+1])
		}
		if match[4] == "" {
			numbers[3] = 1
		}
		return numbers
	}
	return slices.Compare(parse(a), parse(b)) > 0
}

// tidy removes what a working install no longer needs.
func (s *installer) tidy(runtimeDir string) {
	os.RemoveAll(s.app("downloads"))
	entries, _ := os.ReadDir(s.app("runtime"))
	for _, entry := range entries {
		if path := s.app("runtime", entry.Name()); path != runtimeDir {
			os.RemoveAll(path)
		}
	}
}

func (s *installer) remove(ctx context.Context, model, tokens bool) error {
	unlock, err := s.lock()
	if err != nil {
		return err
	}
	defer unlock()
	job, err := s.readJob()
	if err != nil {
		return err
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if s.loaded() {
		if err := s.stop(); err != nil {
			return err
		}
	}
	paths := []string{s.plist(), s.app("bin"), s.app("runtime"), s.app("downloads"),
		filepath.Join(s.logs(), "stdout.log"), filepath.Join(s.logs(), "stderr.log")}
	if tokens {
		paths = append(paths, s.app("tokens.txt"))
	}
	modelDir := filepath.Join(option(job.arguments(), "--model-dir", filepath.Join(s.home, ".cache", "earshot", "models")), mlx.DefaultModel)
	if model {
		for _, a := range s.model {
			path := filepath.Join(modelDir, a.Name)
			paths = append(paths, path, path+".part", path+".lock")
		}
	}
	for _, path := range paths {
		if err := os.RemoveAll(path); err != nil {
			return err
		}
	}
	os.Remove(s.app("setup.lock"))
	// These stay if something else is in them.
	for _, dir := range []string{modelDir, filepath.Dir(modelDir), filepath.Join(s.home, ".cache", "earshot"), s.logs(), s.app()} {
		os.Remove(dir)
	}
	s.report.done("", "")
	return nil
}

func sameFile(a, b string) bool {
	one, err1 := os.ReadFile(a)
	two, err2 := os.ReadFile(b)
	return err1 == nil && err2 == nil && bytes.Equal(one, two)
}

// copyFile makes a new file. macOS can refuse a program whose file was changed in place.
func copyFile(from, to string) error {
	data, err := os.ReadFile(from)
	if err != nil {
		return err
	}
	os.Remove(to)
	return os.WriteFile(to, data, 0o755)
}

func replaceFile(path string, data []byte) error {
	temporary := path + ".new"
	if err := os.WriteFile(temporary, data, 0o644); err != nil {
		return err
	}
	return os.Rename(temporary, path)
}
