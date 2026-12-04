package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// Environment variables. Each flag that has one takes its default from it,
// so a flag given on the command line wins.
const (
	envHost           = "HOMEBRIDGE_MCP_HOST"
	envPort           = "HOMEBRIDGE_MCP_PORT"
	envTLSCert        = "HOMEBRIDGE_MCP_TLS_CERT"
	envTLSKey         = "HOMEBRIDGE_MCP_TLS_KEY"
	envToken          = "HOMEBRIDGE_MCP_TOKEN"
	envTokensFile     = "HOMEBRIDGE_MCP_TOKENS_FILE"
	envAllowedOrigins = "HOMEBRIDGE_MCP_ALLOWED_ORIGINS"
	envReadOnly       = "HOMEBRIDGE_MCP_READ_ONLY"
	envAllowSecrets   = "HOMEBRIDGE_MCP_ALLOW_SECRETS"
	envElicitation    = "HOMEBRIDGE_MCP_ELICITATION"
	envDataDir        = "HOMEBRIDGE_MCP_DATA_DIR"
	envHelper         = "HOMEBRIDGE_MCP_HELPER"
	envUIURL          = "HOMEBRIDGE_URL"
	envUIUsername     = "HOMEBRIDGE_USERNAME"
	envUIPassword     = "HOMEBRIDGE_PASSWORD"
	envUIPasswordFile = "HOMEBRIDGE_PASSWORD_FILE"
	envUIAuth         = "HOMEBRIDGE_UI_AUTH"
	envUISecretsFile  = "HOMEBRIDGE_UI_SECRETS_FILE"
	envUITimeout      = "HOMEBRIDGE_UI_TIMEOUT"
	envRecorder       = "HOMEBRIDGE_MCP_RECORDER"
	envRecordInterval = "HOMEBRIDGE_MCP_RECORD_INTERVAL"
	envHistoryDays    = "HOMEBRIDGE_MCP_HISTORY_DAYS"
	envMetrics        = "HOMEBRIDGE_MCP_METRICS"
	envMetricsPublic  = "HOMEBRIDGE_MCP_METRICS_PUBLIC"
)

// Defaults.
const (
	defaultUIURL         = "http://127.0.0.1:8581"
	defaultHelper        = "sudo -n /usr/local/bin/homebridge-mcp helper"
	defaultUISecretsFile = "/var/lib/homebridge/.uix-secrets"
	tokensFileName       = "tokens.json"
)

// Ways to authenticate to the Homebridge UI (-ui-auth).
const (
	uiAuthPassword    = "password"
	uiAuthHelper      = "helper"
	uiAuthSecretsFile = "secrets-file"
)

// settings is the server's configuration after flags and environment.
type settings struct {
	http           bool
	metrics        bool
	metricsPublic  bool
	host           string
	port           int
	tlsCert        string
	tlsKey         string
	token          string // HOMEBRIDGE_MCP_TOKEN; environment only
	tokensFile     string
	allowedOrigins []string
	readOnly       bool
	allowSecrets   bool
	elicitation    bool
	dataDir        string
	helper         []string
	showVersion    bool

	recorder       bool // default: on with -http, off with stdio
	recordInterval time.Duration
	historyDays    int

	uiURL          string
	uiUsername     string
	uiPassword     string // environment or password file only
	uiAuth         string
	uiSecretsFile  string
	uiSecretsGiven bool // -ui-secrets-file was set, not defaulted
	uiTimeout      time.Duration
}

// defaultDataDir is where state lives when -data-dir is not given.
func defaultDataDir() string {
	if runtime.GOOS == "linux" {
		return "/var/lib/homebridge-mcp"
	}
	if dir, err := os.UserConfigDir(); err == nil {
		return filepath.Join(dir, "homebridge-mcp")
	}
	return "/var/lib/homebridge-mcp"
}

// envDefaults reads typed defaults from the environment, collecting errors
// so all of them are reported at once.
type envDefaults struct {
	getenv func(string) string
	errs   []error
}

func (e *envDefaults) str(name, def string) string {
	if v := e.getenv(name); v != "" {
		return v
	}
	return def
}

func (e *envDefaults) boolean(name string, def bool) bool {
	v := e.getenv(name)
	if v == "" {
		return def
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		e.errs = append(e.errs, fmt.Errorf("%s=%q: give true or false", name, v))
		return def
	}
	return b
}

func (e *envDefaults) integer(name string, def int) int {
	v := e.getenv(name)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		e.errs = append(e.errs, fmt.Errorf("%s=%q: give a number", name, v))
		return def
	}
	return n
}

func (e *envDefaults) duration(name string, def time.Duration) time.Duration {
	v := e.getenv(name)
	if v == "" {
		return def
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		e.errs = append(e.errs, fmt.Errorf("%s=%q: give a duration such as 30s", name, v))
		return def
	}
	return d
}

// parseSettings reads the serve flags in args and the environment.
func parseSettings(args []string, getenv func(string) string, stderr io.Writer) (*settings, error) {
	env := &envDefaults{getenv: getenv}
	s := &settings{}
	fs := flag.NewFlagSet("homebridge-mcp", flag.ContinueOnError)
	fs.SetOutput(stderr)

	fs.BoolVar(&s.http, "http", false, "serve Streamable HTTP instead of stdio")
	fs.StringVar(&s.host, "host", env.str(envHost, "127.0.0.1"), "address to listen on with -http")
	fs.IntVar(&s.port, "port", env.integer(envPort, 8582), "port to listen on with -http")
	fs.StringVar(&s.tlsCert, "tls-cert", env.str(envTLSCert, ""), "TLS certificate file (with -tls-key)")
	fs.StringVar(&s.tlsKey, "tls-key", env.str(envTLSKey, ""), "TLS key file (with -tls-cert)")
	fs.StringVar(&s.tokensFile, "tokens-file", env.str(envTokensFile, ""), "named, scoped HTTP tokens (default <data-dir>/tokens.json)")
	origins := fs.String("allowed-origins", env.str(envAllowedOrigins, ""), "extra browser origins allowed, comma-separated")
	fs.BoolVar(&s.readOnly, "read-only", env.boolean(envReadOnly, false), "cap every session at read scope")
	fs.BoolVar(&s.allowSecrets, "allow-secrets", env.boolean(envAllowSecrets, false), "let admin sessions ask for real secret values")
	fs.BoolVar(&s.elicitation, "elicitation", env.boolean(envElicitation, true), "ask the user to confirm destructive tools")
	fs.StringVar(&s.dataDir, "data-dir", env.str(envDataDir, defaultDataDir()), "directory for the server's state")
	helper := fs.String("helper", env.str(envHelper, defaultHelper), "command that runs privileged operations")
	fs.BoolVar(&s.showVersion, "version", false, "print the version and exit")
	fs.BoolVar(&s.recorder, "recorder", false, "record Homebridge history (default on with -http, off with stdio)")
	fs.DurationVar(&s.recordInterval, "record-interval", env.duration(envRecordInterval, 60*time.Second), "interval of host samples and of polling when a live feed is down")
	fs.IntVar(&s.historyDays, "history-days", env.integer(envHistoryDays, 7), "days of recorded history kept")
	fs.BoolVar(&s.metrics, "metrics", env.boolean(envMetrics, false), "serve Prometheus metrics at /metrics with -http")
	fs.BoolVar(&s.metricsPublic, "metrics-public", env.boolean(envMetricsPublic, false), "serve /metrics without a token (loopback listener only)")

	fs.StringVar(&s.uiURL, "ui-url", env.str(envUIURL, defaultUIURL), "the Homebridge UI")
	passwordFile := fs.String("ui-password-file", env.str(envUIPasswordFile, ""), "read the Homebridge UI password from this file")
	fs.StringVar(&s.uiAuth, "ui-auth", env.str(envUIAuth, uiAuthPassword), "how to authenticate to the Homebridge UI: password, helper or secrets-file")
	fs.StringVar(&s.uiSecretsFile, "ui-secrets-file", env.str(envUISecretsFile, defaultUISecretsFile), "the Homebridge UI's key file")
	fs.DurationVar(&s.uiTimeout, "ui-timeout", env.duration(envUITimeout, 30*time.Second), "Homebridge UI request timeout")

	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	if fs.NArg() > 0 {
		return nil, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if len(env.errs) > 0 {
		return nil, errors.Join(env.errs...)
	}
	recorderGiven := false
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "ui-secrets-file":
			s.uiSecretsGiven = true
		case "recorder":
			recorderGiven = true
		}
	})
	if !recorderGiven {
		s.recorder = env.boolean(envRecorder, s.http)
		if len(env.errs) > 0 {
			return nil, errors.Join(env.errs...)
		}
	}
	if getenv(envUISecretsFile) != "" {
		s.uiSecretsGiven = true
	}

	s.token = getenv(envToken)
	s.uiUsername = getenv(envUIUsername)
	s.uiPassword = getenv(envUIPassword)
	s.helper = strings.Fields(*helper)
	for _, o := range strings.Split(*origins, ",") {
		if o = strings.TrimSpace(o); o != "" {
			s.allowedOrigins = append(s.allowedOrigins, o)
		}
	}
	if s.tokensFile == "" {
		s.tokensFile = filepath.Join(s.dataDir, tokensFileName)
	}

	if *passwordFile != "" {
		if s.uiPassword != "" {
			return nil, fmt.Errorf("set %s or -ui-password-file, not both", envUIPassword)
		}
		pw, err := readPasswordFile(*passwordFile)
		if err != nil {
			return nil, err
		}
		s.uiPassword = pw
	}
	return s, s.validate()
}

func (s *settings) validate() error {
	if s.port < 1 || s.port > 65535 {
		return fmt.Errorf("-port %d: give a port from 1 to 65535", s.port)
	}
	if (s.tlsCert == "") != (s.tlsKey == "") {
		return errors.New("-tls-cert and -tls-key go together: give both or neither")
	}
	if s.uiTimeout <= 0 {
		return errors.New("-ui-timeout must be positive")
	}
	if s.recordInterval < 10*time.Second || s.recordInterval > time.Hour {
		return fmt.Errorf("-record-interval %s: give a duration from 10s to 1h", s.recordInterval)
	}
	if s.historyDays < 1 || s.historyDays > 365 {
		return fmt.Errorf("-history-days %d: give a number of days from 1 to 365", s.historyDays)
	}
	if s.metrics && !s.http {
		return errors.New("-metrics needs -http")
	}
	if s.metricsPublic && !s.metrics {
		return errors.New("-metrics-public needs -metrics")
	}
	if s.metricsPublic && !isLoopbackHost(s.host) {
		return fmt.Errorf("-metrics-public needs a loopback -host, not %q: metrics name your accessories and rooms", s.host)
	}
	if !filepath.IsAbs(s.dataDir) {
		return fmt.Errorf("-data-dir %q: give an absolute path", s.dataDir)
	}
	switch s.uiAuth {
	case uiAuthPassword, uiAuthSecretsFile:
	case uiAuthHelper:
		if len(s.helper) == 0 {
			return errors.New("-ui-auth helper needs a -helper command")
		}
	default:
		return fmt.Errorf("-ui-auth %q: use password, helper or secrets-file", s.uiAuth)
	}
	return nil
}

// readPasswordFile reads a password file, refusing one that other users can
// read. One trailing newline is removed.
func readPasswordFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("password file: %w", err)
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return "", fmt.Errorf("password file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("password file %s is not a regular file", path)
	}
	if info.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("password file %s can be read by other users (mode %04o); restrict it with: chmod 600 %s", path, info.Mode().Perm(), path)
	}
	b, err := io.ReadAll(io.LimitReader(f, 4096))
	if err != nil {
		return "", fmt.Errorf("password file: %w", err)
	}
	pw := strings.TrimSuffix(strings.TrimSuffix(string(b), "\n"), "\r")
	if pw == "" {
		return "", fmt.Errorf("password file %s is empty", path)
	}
	return pw, nil
}
