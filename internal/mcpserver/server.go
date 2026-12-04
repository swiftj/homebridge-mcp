// Package mcpserver builds the homebridge-mcp MCP server and its HTTP front end.
package mcpserver

import (
	"context"
	"log/slog"
	"runtime"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/swiftj/homebridge-mcp/internal/audit"
	"github.com/swiftj/homebridge-mcp/internal/auth"
	"github.com/swiftj/homebridge-mcp/internal/jobs"
	"github.com/swiftj/homebridge-mcp/internal/notify"
	"github.com/swiftj/homebridge-mcp/internal/promtext"
	"github.com/swiftj/homebridge-mcp/internal/recorder"
	"github.com/swiftj/homebridge-mcp/internal/scenes"
	"github.com/swiftj/homebridge-mcp/internal/watchdog"
)

// Name is the MCP implementation name reported to clients.
const Name = "homebridge-mcp"

// Info describes this server process. It is the output of get_mcp_server_info.
type Info struct {
	Name      string `json:"name" jsonschema:"MCP server name"`
	Version   string `json:"version" jsonschema:"homebridge-mcp version"`
	GoVersion string `json:"goVersion" jsonschema:"Go toolchain the binary was built with"`
	OS        string `json:"os" jsonschema:"operating system the server runs on"`
	Arch      string `json:"arch" jsonschema:"CPU architecture the server runs on"`
}

// Options configures the server built for one session.
type Options struct {
	// Principal is who the session acts for. Its scope decides which tools
	// are registered: a tool the scope does not allow is left out of the
	// tool list. A zero Principal gets no write tools.
	Principal auth.Principal
	// ReadOnly caps the session at read scope, whatever Principal allows.
	ReadOnly bool
	// AllowSecrets lets admin sessions ask get_config for real secret
	// values. Ignored when ReadOnly.
	AllowSecrets bool
	// Elicitation asks the user to confirm destructive tools when the
	// client supports elicitation.
	Elicitation bool
	// Audit receives every call of a tool that is not read-only. Nil
	// disables auditing.
	Audit audit.Sink
	// Logger receives failures that must not fail a call, such as an audit
	// write error. Nil discards them.
	Logger *slog.Logger
	// Changes is the change history every write tool records into. Nil
	// records nothing (and the change tools report that history is off).
	// It is shared by every session of the process.
	Changes ChangeLog
	// ReservedPorts are ports config validation keeps bridges off: the
	// Homebridge UI's port and this server's HTTP port.
	ReservedPorts []int
	// History is the recorder's store the history tools read. Nil means
	// the recorder is off: those tools say so.
	History recorder.Scanner
	// HistoryDays is the recorder's retention, bounding history queries.
	HistoryDays int
	// Live, when set, gets every session server so resource subscribers
	// are told about changes the recorder sees.
	Live *LiveHub
	// Scenes is the scene store, shared by every session. Nil leaves out
	// the scene tools and the scene resource.
	Scenes *scenes.Store
	// Jobs is the job runner, shared by every session. Nil leaves out the
	// plugin install, update and uninstall tools, restore_backup and the
	// job tools.
	Jobs *jobs.Runner
	// NPM is the npm registry and GitHub client for preflight, trust and
	// upgrade checks. Nil leaves out those checks' tools and the plugin
	// change tools.
	NPM NPMSource
	// PluginFallback runs npm on the host when the Homebridge UI is
	// unreachable. Nil means no fallback.
	PluginFallback PluginFallback
	// Settle, HealthPoll and JobWait tune plugin jobs: how long the health
	// watch after a restart lasts (2 minutes), how often it polls (5 s),
	// and the longest a tool waits for its job (120 s). Zero means the
	// default; tests shorten them.
	Settle, HealthPoll, JobWait time.Duration
	// UpTimeout bounds the wait for Homebridge to come up after a restore,
	// a Homebridge or Node.js change, or a rebuild (10 minutes).
	UpTimeout time.Duration
	// Node is the Node.js release data and Apt the apt package releases,
	// for get_node_status and Homebridge and Node.js changes. Nil leaves
	// out what needs them.
	Node NodeSource
	Apt  AptSource
	// Host runs privileged host operations through the helper. Nil (no
	// -helper, or the Homebridge UI is on another host) means the changes
	// that need them report that they are unavailable.
	Host HostOps
	// Notifications is the notification channel and alert rule store,
	// shared by every session; Sender sends its messages. Nil leaves out
	// the channel and rule tools.
	Notifications *notify.Store
	Sender        NotifySender
	// Alerts is the watchdog. Nil (the recorder is off) leaves out
	// list_alerts and the alerts resource.
	Alerts AlertSource
	// Exposure describes how this server is reached and where its state
	// is, for run_security_audit.
	Exposure Exposure
	// Metrics counts tool calls by tool and outcome for /metrics. Nil
	// counts nothing.
	Metrics *promtext.Counters
}

// Exposure is how this server is reached and where its state is kept.
type Exposure struct {
	// HTTP is set when serving Streamable HTTP; Host is the listen address
	// and TLS whether it serves HTTPS.
	HTTP bool
	Host string
	TLS  bool
	// DataDir and TokensFile are checked for permissions.
	DataDir    string
	TokensFile string
}

// NotifySender sends one notification. *notify.Sender implements it.
type NotifySender interface {
	Send(ctx context.Context, c notify.Channel, msg notify.Message) error
}

// AlertSource is the watchdog's alerts. *watchdog.Watchdog implements it.
type AlertSource interface {
	Active() []watchdog.Alert
	Alerts(since time.Time) []watchdog.Alert
}

var (
	_ NotifySender = (*notify.Sender)(nil)
	_ AlertSource  = (*watchdog.Watchdog)(nil)
)

// scope is the session's effective scope.
func (o Options) scope() auth.Scope {
	if o.ReadOnly || !o.Principal.Scope.Valid() {
		return auth.ScopeRead
	}
	return o.Principal.Scope
}

// New returns an MCP server for one session with every tool its scope
// allows, plus the Homebridge resources, which every scope gets. With a nil
// hb only the tools that do not need Homebridge are registered.
func New(version string, hb Homebridge, opts Options) *mcp.Server {
	var serverOpts *mcp.ServerOptions
	if hb != nil {
		serverOpts = &mcp.ServerOptions{CompletionHandler: completionHandler(hb, opts.Scenes)}
		if opts.Live != nil {
			subscriptionHandlers(serverOpts)
		}
	}
	s := mcp.NewServer(&mcp.Implementation{Name: Name, Version: version}, serverOpts)
	if hb != nil && opts.Live != nil {
		opts.Live.add(s)
	}

	closedWorld := false
	mcp.AddTool(s, &mcp.Tool{
		Name:        "get_mcp_server_info",
		Description: "Report the version and platform of the homebridge-mcp server itself (not of Homebridge).",
		Annotations: &mcp.ToolAnnotations{
			Title:         "Get MCP server info",
			ReadOnlyHint:  true,
			OpenWorldHint: &closedWorld,
		},
	}, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, Info, error) {
		return nil, Info{
			Name:      Name,
			Version:   version,
			GoVersion: runtime.Version(),
			OS:        runtime.GOOS,
			Arch:      runtime.GOARCH,
		}, nil
	})

	if hb != nil {
		r := newRegistry(s, opts)
		registerHomebridgeTools(r, hb)
		registerPrompts(r)
		registerResources(s, hb, opts.Scenes)
		if opts.Alerts != nil {
			registerAlertsResource(s, opts.Alerts)
		}
	}
	return s
}
