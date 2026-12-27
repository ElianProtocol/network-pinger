package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

const maxTargets = 1000

const usage = "Usage: network-pinger [-timeout 3s] [-file urls.txt] [-log checks.jsonl] [URL ...]\n" +
	"Checks only explicitly supplied HTTP(S) URLs; use -h for this message.\n"

type config struct {
	timeout time.Duration
	logPath string
	targets []*url.URL
}

type result struct {
	Timestamp string `json:"timestamp"`
	Index     int    `json:"index"`
	Origin    string `json:"origin"`
	Reachable bool   `json:"reachable"`
	Healthy   bool   `json:"healthy"`
	Status    int    `json:"status,omitempty"`
	HeaderMS  int64  `json:"header_ms"`
	Error     string `json:"error,omitempty"`
}

// parseArgs validates every target before the first network request. Never echo
// an invalid URL: its credentials, query or path might contain sensitive data.
func parseArgs(args []string) (config, error) {
	var c config
	f := flag.NewFlagSet("network-pinger", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	var filePath string
	f.DurationVar(&c.timeout, "timeout", 3*time.Second, "request timeout")
	f.StringVar(&filePath, "file", "", "one URL per line")
	f.StringVar(&c.logPath, "log", "", "optional JSON Lines log")
	if err := f.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return c, flag.ErrHelp
		}
		return c, errors.New("invalid arguments (see -h)")
	}
	if c.timeout <= 0 || c.timeout > time.Minute {
		return c, errors.New("timeout must be positive and at most 1 minute")
	}
	if len(f.Args()) > maxTargets {
		return c, errors.New("too many targets")
	}
	raw := append([]string(nil), f.Args()...)
	if filePath != "" {
		info, err := os.Stat(filePath)
		if err != nil || !info.Mode().IsRegular() {
			return c, errors.New("URL list must be a readable regular file")
		}
		in, err := os.Open(filePath)
		if err != nil {
			return c, errors.New("cannot open URL list")
		}
		defer in.Close()
		scanner := bufio.NewScanner(io.LimitReader(in, 8*1024*1024+1))
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if line != "" && !strings.HasPrefix(line, "#") {
				if len(raw) >= maxTargets {
					return c, errors.New("too many targets")
				}
				raw = append(raw, line)
			}
		}
		if err := scanner.Err(); err != nil || info.Size() > 8*1024*1024 {
			return c, errors.New("cannot read URL list (file or line too large)")
		}
	}
	if len(raw) == 0 {
		return c, errors.New("provide at least one URL")
	}
	for i, value := range raw {
		u, err := url.Parse(value)
		if len(value) > 4096 || err != nil || u.Hostname() == "" ||
			(u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.Fragment != "" {
			return c, fmt.Errorf("invalid HTTP(S) URL at target %d (credentials and fragments are not allowed)", i+1)
		}
		c.targets = append(c.targets, u)
	}
	return c, nil
}

func newClient(timeout time.Duration) *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	// Do not send target URLs through an implicit proxy from environment vars.
	transport.Proxy = nil
	return &http.Client{
		Timeout:   timeout,
		Transport: transport,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// checkSite measures the time until response headers are available, not body
// download time. A non-2xx response proves HTTP reachability but not health.
func checkSite(client *http.Client, target *url.URL, index int) result {
	r := result{Timestamp: time.Now().UTC().Format(time.RFC3339Nano), Index: index, Origin: target.Scheme + "://" + target.Host}
	start := time.Now()
	resp, err := client.Get(target.String())
	r.HeaderMS = time.Since(start).Milliseconds()
	if err != nil {
		var netErr net.Error
		var dnsErr *net.DNSError
		switch {
		case errors.As(err, &netErr) && netErr.Timeout():
			r.Error = "timeout"
		case errors.As(err, &dnsErr):
			r.Error = "dns"
		default:
			r.Error = "transport_or_tls"
		}
		return r
	}
	defer resp.Body.Close()
	r.Reachable = true
	r.Status = resp.StatusCode
	r.Healthy = resp.StatusCode >= 200 && resp.StatusCode < 300
	return r
}

// openLog deliberately refuses non-regular or broadly readable existing files.
// Run in a trusted directory; this portable check is not a filesystem sandbox.
func openLog(path string) (*os.File, error) {
	info, err := os.Lstat(path)
	var file *os.File
	if os.IsNotExist(err) {
		file, err = os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	} else if err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0077 == 0 {
		file, err = os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0600)
	} else {
		return nil, errors.New("log must be a private regular file")
	}
	if err != nil {
		return nil, errors.New("cannot open log")
	}
	actual, err := file.Stat()
	if err != nil || !actual.Mode().IsRegular() || actual.Mode().Perm()&0077 != 0 ||
		(info != nil && !os.SameFile(info, actual)) {
		file.Close()
		return nil, errors.New("log changed or permissions are unsafe")
	}
	return file, nil
}

// run returns 0 for an entirely healthy set, 1 for an unhealthy target, or 2
// for invalid arguments and local I/O errors. Results are one JSON object per line.
func run(args []string, out, errOut io.Writer) int {
	c, err := parseArgs(args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(out, usage)
			return 0
		}
		fmt.Fprintln(errOut, err)
		fmt.Fprint(errOut, usage)
		return 2
	}
	var destination io.Writer = out
	var logFile *os.File
	if c.logPath != "" {
		logFile, err = openLog(c.logPath)
		if err != nil {
			fmt.Fprintln(errOut, err)
			return 2
		}
		destination = io.MultiWriter(out, logFile)
	}
	client := newClient(c.timeout)
	defer client.CloseIdleConnections()
	encoder := json.NewEncoder(destination)
	code := 0
	for i, target := range c.targets {
		r := checkSite(client, target, i+1)
		if err := encoder.Encode(r); err != nil {
			fmt.Fprintln(errOut, "cannot write result")
			code = 2
			break
		}
		if !r.Healthy {
			code = 1
		}
	}
	if logFile != nil {
		syncErr := logFile.Sync()
		closeErr := logFile.Close()
		if syncErr != nil || closeErr != nil {
			fmt.Fprintln(errOut, "cannot flush or close log")
			code = 2
		}
	}
	return code
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}
