package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os/exec"
	"regexp"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	dnsSD       = "/usr/bin/dns-sd"
	serviceType = "_earshot._tcp"
	repository  = "https://github.com/brennanMKE/Earshot"
)

// Features this server has now, as bits of one number. Clients rely on the values:
// add new ones at the end, and never reuse one.
const (
	featureTranscription = 1 << iota // real transcription, not the development stub
	featureEndOfTurn                 // the page and modules that detect the end of a turn
)

var (
	plainHost = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	plainPath = regexp.MustCompile(`^(/|(/[A-Za-z0-9._~-]+)+)$`)
)

// advertisement is what clients on the local network can read about this server.
// Everyone there sees it, so it never says anything about tokens but whether one is needed.
type advertisement struct {
	scheme string
	host   string // empty: clients use this computer's .local name
	port   int
	path   string
}

// parseAdvertise checks the setting before the server starts. The result is nil for
// "auto" and "off", and otherwise what the URL describes.
func parseAdvertise(setting string) (*advertisement, error) {
	if setting == "auto" || setting == "off" {
		return nil, nil
	}
	invalid := errors.New("invalid advertise setting: use auto, off or a base URL such as https://name.example/earshot")
	base, err := url.Parse(setting)
	if err != nil || base.Hostname() == "" || base.User != nil || base.RawQuery != "" || base.Fragment != "" {
		return nil, invalid
	}
	port := 80
	switch base.Scheme {
	case "http":
	case "https":
		port = 443
	default:
		return nil, invalid
	}
	if text := base.Port(); text != "" {
		port, err = strconv.Atoi(text)
		if err != nil || port < 1 || port > 65535 {
			return nil, invalid
		}
	}
	path := strings.TrimRight(base.EscapedPath(), "/")
	if path == "" {
		path = "/"
	}
	// Clients skip a service with anything else in these, so refuse it here, where someone sees it.
	if !plainHost.MatchString(base.Hostname()) || len(base.Hostname()) > 253 ||
		!plainPath.MatchString(path) || len(path) > 200 || strings.Contains(path+"/", "/../") {
		return nil, invalid
	}
	return &advertisement{scheme: base.Scheme, host: base.Hostname(), port: port, path: path}, nil
}

// automatic describes a server that listens on every address, and is nil for any other:
// the .local name stands for all of them, so one that answers on a few cannot use it.
func automatic(address net.Addr) *advertisement {
	tcp, ok := address.(*net.TCPAddr)
	if !ok || !tcp.IP.IsUnspecified() {
		return nil
	}
	return &advertisement{scheme: "http", port: tcp.Port, path: "/"}
}

func (a advertisement) arguments(noAuth bool, features uint64, commit string) []string {
	auth := "bearer"
	if noAuth {
		auth = "none"
	}
	// An empty instance name means the computer's name.
	arguments := []string{"-R", "", serviceType, "local", strconv.Itoa(a.port),
		"txtvers=1", "scheme=" + a.scheme, "path=" + a.path}
	if a.host != "" {
		arguments = append(arguments, "host="+a.host)
	}
	arguments = append(arguments, "api=1", "auth="+auth, "features="+strconv.FormatUint(features, 10),
		"name=Earshot", "version="+version)
	if commit != "" {
		arguments = append(arguments, "commit="+commit)
	}
	return append(arguments, "repo="+repository)
}

// buildCommit is the commit that Go recorded in this binary, or empty if it did not.
func buildCommit() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	return commitFrom(info.Settings)
}

func commitFrom(settings []debug.BuildSetting) string {
	values := map[string]string{}
	for _, setting := range settings {
		values[setting.Key] = setting.Value
	}
	commit := values["vcs.revision"]
	if len(commit) > 12 {
		commit = commit[:12]
	}
	if commit != "" && values["vcs.modified"] == "true" {
		commit += "-dirty"
	}
	return commit
}

// keeper runs dns-sd until its standard input closes. That happens however the server
// ends, even by SIGKILL, so an advertisement cannot outlive it.
const keeper = `exec 3<&0
"$@" 3<&- </dev/null &
child=$!
(read -r _; kill "$child") <&3 >/dev/null 2>&1 &
watcher=$!
wait "$child"
status=$?
kill "$watcher" 2>/dev/null
exit "$status"`

// advertise runs the command until ctx ends. The returned function waits for it to stop.
// A failure is logged and does not affect the server.
func advertise(ctx context.Context, command string, arguments []string) (wait func()) {
	cmd := exec.Command("/bin/sh", append([]string{"-c", keeper, "sh", command}, arguments...)...)
	// Control-C in a terminal reaches the server only, which then stops this.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	input, err := cmd.StdinPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		logger.Warn("not advertised on the local network", "error", err)
		return func() {}
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	done := make(chan struct{})
	go func() {
		defer close(done)
		select {
		case err := <-exited:
			if ctx.Err() == nil {
				logger.Warn("no longer advertised on the local network", "error", fmt.Sprint(err))
			}
		case <-ctx.Done():
			input.Close()
			select {
			case <-exited:
			case <-time.After(2 * time.Second):
				_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			}
		}
	}()
	return func() { <-done }
}
