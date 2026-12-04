package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/swiftj/homebridge-mcp/internal/hbui"
)

// systemParts are the four host metric routes, in the reference's order and
// under the reference's names (the RAM route is reported as "memory").
var systemParts = []struct {
	name   string
	metric hbui.SystemMetric
}{
	{"cpu", hbui.MetricCPU},
	{"memory", hbui.MetricRAM},
	{"network", hbui.MetricNetwork},
	{"uptime", hbui.MetricUptime},
}

// systemInfo is the four metric answers as decoded JSON. A part whose route
// failed is absent from values and named in errors.
type systemInfo struct {
	values map[string]any
	errors map[string]string
}

// fetchSystemInfo reads the four metrics concurrently. It fails only when all
// four fail, with the first part's error, like the reference client.
func fetchSystemInfo(ctx context.Context, hb Homebridge) (systemInfo, error) {
	raws := make([]json.RawMessage, len(systemParts))
	errs := make([]error, len(systemParts))
	var wg sync.WaitGroup
	for i, p := range systemParts {
		wg.Go(func() {
			raws[i], errs[i] = hb.SystemMetric(ctx, p.metric)
		})
	}
	wg.Wait()

	info := systemInfo{values: map[string]any{}, errors: map[string]string{}}
	for i, p := range systemParts {
		if errs[i] == nil {
			var v any
			if err := json.Unmarshal(raws[i], &v); err != nil {
				errs[i] = fmt.Errorf("invalid JSON from /api/status/%s: %w", p.metric, err)
			} else {
				info.values[p.name] = v
				continue
			}
		}
		info.errors[p.name] = errs[i].Error()
	}
	if len(info.values) == 0 {
		return systemInfo{}, errs[0]
	}
	return info, nil
}

// The summary keeps the reference's field order; null fields are unknown.
type systemSummary struct {
	CPU     *cpuSummary       `json:"cpu,omitempty"`
	Memory  *memorySummary    `json:"memory,omitempty"`
	Network *networkSummary   `json:"network,omitempty"`
	Uptime  *uptimeSummary    `json:"uptime,omitempty"`
	Note    string            `json:"note,omitempty"`
	Errors  map[string]string `json:"errors,omitempty"`
}

type cpuSummary struct {
	LoadPercent          *float64 `json:"loadPercent"`
	RecentAvgLoadPercent *float64 `json:"recentAvgLoadPercent"`
	RecentMaxLoadPercent *float64 `json:"recentMaxLoadPercent"`
	TemperatureC         *float64 `json:"temperatureC"`
}

type memorySummary struct {
	TotalMB     float64  `json:"totalMB"`
	AvailableMB *float64 `json:"availableMB"`
	UsedPercent *float64 `json:"usedPercent"`
}

type networkSummary struct {
	Interface    any      `json:"interface"`
	State        any      `json:"state"`
	ReceivedKBps *float64 `json:"receivedKBps"`
	SentKBps     *float64 `json:"sentKBps"`
}

type uptimeSummary struct {
	HostSeconds         *float64 `json:"hostSeconds"`
	HomebridgeUISeconds *float64 `json:"homebridgeUiSeconds"`
	ServerTime          *string  `json:"serverTime"`
	Timezone            any      `json:"timezone"`
}

const monitoringOffNote = "Server metrics monitoring is turned off in the Homebridge UI settings, so CPU and memory are not available."

const mebibyte = 1024 * 1024

// summarizeSystemInfo condenses the UI's metrics as the reference's
// summarizeSystemInfo does: the load and memory histories are summarized,
// not returned. JavaScript semantics are kept where they matter: a part is
// used only when truthy, a number only when it is a JSON number, and
// "?? null" turns a missing field into null.
func summarizeSystemInfo(info systemInfo) (systemSummary, error) {
	cpu, hasCPU := info.values["cpu"]
	memory, hasMemory := info.values["memory"]
	network := info.values["network"]
	uptime := info.values["uptime"]

	var history []float64
	if list, ok := field(cpu, "cpuLoadHistory").([]any); ok {
		for _, v := range list {
			if n, ok := v.(float64); ok {
				history = append(history, n)
			}
		}
	}
	temperature := field(field(cpu, "cpuTemperature"), "main")
	mem, memSet := lookup(memory, "mem")
	net := field(network, "net")
	tm := field(uptime, "time")

	// Glass UI answers zero load, no history and no memory when metrics
	// monitoring is off.
	monitoringOff := hasMemory && memSet && mem == nil && len(history) == 0

	var out systemSummary
	if hasCPU && truthy(cpu) && !monitoringOff {
		c := &cpuSummary{}
		if n, ok := number(field(cpu, "currentLoad")); ok {
			c.LoadPercent = ptr(round(n, 1))
		}
		if len(history) > 0 {
			sum, peak := 0.0, math.Inf(-1)
			for _, n := range history {
				sum += n
				peak = math.Max(peak, n)
			}
			c.RecentAvgLoadPercent = ptr(round(sum/float64(len(history)), 1))
			c.RecentMaxLoadPercent = ptr(round(peak, 1))
		}
		if t, ok := number(temperature); ok && t >= 0 {
			c.TemperatureC = ptr(round(t, 1))
		}
		out.CPU = c
	}
	if total, ok := number(field(mem, "total")); ok && truthy(mem) && total > 0 {
		m := &memorySummary{TotalMB: jsRound(total / mebibyte)}
		if avail, ok := number(field(mem, "available")); ok {
			m.AvailableMB = ptr(jsRound(avail / mebibyte))
			m.UsedPercent = ptr(round((1-avail/total)*100, 1))
		}
		out.Memory = m
	}
	if truthy(net) {
		n := &networkSummary{Interface: field(net, "iface"), State: field(net, "operstate")}
		if rx, ok := number(field(net, "rx_sec")); ok {
			n.ReceivedKBps = ptr(round(rx/1024, 1))
		}
		if tx, ok := number(field(net, "tx_sec")); ok {
			n.SentKBps = ptr(round(tx/1024, 1))
		}
		out.Network = n
	}
	if truthy(uptime) {
		u := &uptimeSummary{Timezone: field(tm, "timezone")}
		if s, ok := number(field(tm, "uptime")); ok {
			u.HostSeconds = ptr(jsRound(s))
		}
		if s, ok := number(field(uptime, "processUptime")); ok {
			u.HomebridgeUISeconds = ptr(jsRound(s))
		}
		if ms, ok := number(field(tm, "current")); ok {
			iso, err := isoTime(ms)
			if err != nil {
				return systemSummary{}, err
			}
			u.ServerTime = &iso
		}
		out.Uptime = u
	}
	if monitoringOff {
		out.Note = monitoringOffNote
	}
	if len(info.errors) > 0 {
		out.Errors = info.errors
	}
	return out, nil
}

// lookup is JavaScript's v?.[key]: set reports whether v is an object that
// has the key (so a JSON null value is told apart from a missing field).
func lookup(v any, key string) (value any, set bool) {
	m, ok := v.(map[string]any)
	if !ok {
		return nil, false
	}
	value, set = m[key]
	return value, set
}

// field is v?.[key] ?? null.
func field(v any, key string) any {
	value, _ := lookup(v, key)
	return value
}

// number is the reference's num(): a finite JSON number.
func number(v any) (float64, bool) {
	n, ok := v.(float64)
	return n, ok && !math.IsNaN(n) && !math.IsInf(n, 0)
}

// truthy is JavaScript truthiness for decoded JSON.
func truthy(v any) bool {
	switch v := v.(type) {
	case nil:
		return false
	case bool:
		return v
	case float64:
		return v != 0 && !math.IsNaN(v)
	case string:
		return v != ""
	default:
		return true
	}
}

func ptr[T any](v T) *T { return &v }

// maxJSTime is the largest absolute time value a JavaScript Date holds.
const maxJSTime = 8.64e15

// isoTime is new Date(ms).toISOString().
func isoTime(ms float64) (string, error) {
	ms = math.Trunc(ms)
	if math.Abs(ms) > maxJSTime {
		return "", errors.New("invalid time value")
	}
	t := time.UnixMilli(int64(ms)).UTC()
	if y := t.Year(); y < 0 || y > 9999 {
		sign := "+"
		if y < 0 {
			sign, y = "-", -y
		}
		return fmt.Sprintf("%s%06d%s", sign, y, t.Format("-01-02T15:04:05.000Z")), nil
	}
	return t.Format("2006-01-02T15:04:05.000Z"), nil
}

func registerSystemTools(s *mcp.Server, hb Homebridge) {
	addTool(s, toolSpec{
		Name:  "get_system_info",
		Title: "Host system info",
		Description: "Get the load of the machine running Homebridge: CPU load (now, recent average and peak) and temperature, memory total, available and used %, " +
			"network throughput on the default interface, host and Homebridge UI uptime, and the server time. " +
			"Use it to check whether the host is overloaded or short of memory; for Node.js, OS and paths use get_server_status. " +
			"CPU and memory are missing when server metrics monitoring is turned off in the Homebridge UI.",
		Hints: readOnly,
	}, handle("getting system info", func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
		info, err := fetchSystemInfo(ctx, hb)
		if err != nil {
			return nil, nil, err
		}
		summary, err := summarizeSystemInfo(info)
		if err != nil {
			return nil, nil, err
		}
		res, err := jsonResult(summary)
		return res, nil, err
	}))
}
