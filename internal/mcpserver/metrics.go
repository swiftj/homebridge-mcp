package mcpserver

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"sort"
	"time"

	"github.com/swiftj/homebridge-mcp/internal/jobs"
	"github.com/swiftj/homebridge-mcp/internal/promtext"
	"github.com/swiftj/homebridge-mcp/internal/recorder"
)

// Prometheus metrics (docs/services.md, Prometheus metrics).

// MetricsPath is where the metrics are served when enabled.
const MetricsPath = "/metrics"

// metricsTimeout bounds the Homebridge UI calls of one scrape.
const metricsTimeout = 10 * time.Second

// MetricsSource is what /metrics reads. Every field but HB may be nil.
type MetricsSource struct {
	HB       Homebridge
	History  recorder.Scanner
	Jobs     *jobs.Runner
	Alerts   AlertSource
	Counters *promtext.Counters
	Logger   *slog.Logger
	// now replaces time.Now in tests.
	now func() time.Time
}

// MetricsHandler serves the metrics of src in Prometheus text format. It
// does no authentication; HTTPConfig.Metrics puts it behind the checks.
func MetricsHandler(src MetricsSource) http.Handler {
	if src.Logger == nil {
		src.Logger = slog.New(slog.DiscardHandler)
	}
	if src.now == nil {
		src.now = time.Now
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), metricsTimeout)
		defer cancel()
		var buf bytes.Buffer
		if err := writeMetrics(ctx, &buf, src); err != nil {
			src.Logger.Error("writing metrics", "err", err)
			http.Error(w, "metrics failed", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", promtext.ContentType)
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(buf.Bytes())
	})
}

func boolGauge(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

func writeMetrics(ctx context.Context, buf *bytes.Buffer, src MetricsSource) error {
	pw := promtext.NewWriter(buf)
	l := func(name, value string) promtext.Label { return promtext.Label{Name: name, Value: value} }
	scrapeOK := 1.0

	// Homebridge.
	if src.HB != nil {
		pw.Family("homebridge_up", "Whether Homebridge reports itself up (1) or not (0).", promtext.Gauge)
		st, err := src.HB.HomebridgeStatus(ctx)
		status, _ := st["status"].(string)
		if err != nil {
			scrapeOK = 0
		}
		pw.Sample("homebridge_up", nil, boolGauge(err == nil && (status == "ok" || status == "up")))

		if raw, err := src.HB.ChildBridges(ctx); err == nil {
			pw.Family("homebridge_child_bridge_up", "Whether a child bridge is up (1) or not (0).", promtext.Gauge)
			for _, b := range summarizeChildBridges(raw) {
				pw.Sample("homebridge_child_bridge_up", []promtext.Label{
					l("username", deref(b.Username)), l("name", deref(b.Name)), l("plugin", deref(b.Plugin)),
				}, boolGauge(deref(b.Status) == "ok"))
			}
		} else {
			scrapeOK = 0
		}

		if accs, err := src.HB.Accessories(ctx); err == nil {
			rooms := map[string]string{}
			if layout, err := src.HB.AccessoryLayout(ctx); err == nil {
				for _, room := range layout {
					for _, s := range room.Services {
						rooms[s.UniqueID] = room.Name
					}
				}
			}
			pw.Family("homebridge_characteristic", "The value of each numeric or boolean characteristic (booleans as 0 or 1).", promtext.Gauge)
			for _, a := range accs {
				for _, c := range a.ServiceCharacteristics {
					v, ok := metricValue(c.Value)
					if !ok {
						continue
					}
					pw.Sample("homebridge_characteristic", []promtext.Label{
						l("unique_id", a.UniqueID), l("accessory", a.ServiceName), l("service", a.Type),
						l("characteristic", c.Type), l("room", rooms[a.UniqueID]),
					}, v)
				}
			}
		} else {
			scrapeOK = 0
		}
	}

	// Host samples from the recorder.
	if src.History != nil {
		host := latestHostSamples(src.History, src.now())
		for _, m := range []struct{ typ, name, help string }{
			{"cpuLoad", "homebridge_host_cpu_load_percent", "Host CPU load in percent."},
			{"memAvailable", "homebridge_host_memory_available_bytes", "Host memory available."},
			{"memTotal", "homebridge_host_memory_total_bytes", "Host memory in total."},
			{"diskFree", "homebridge_host_disk_free_bytes", "Free space on the Homebridge storage path."},
			{"diskTotal", "homebridge_host_disk_total_bytes", "Size of the file system of the Homebridge storage path."},
			{"logSize", "homebridge_log_size_bytes", "Size of the Homebridge log file."},
			{"cpuTemp", "homebridge_host_cpu_temperature_celsius", "Host CPU temperature."},
		} {
			if v, ok := host[m.typ]; ok {
				pw.Family(m.name, m.help, promtext.Gauge)
				pw.Sample(m.name, nil, v)
			}
		}
	}

	// Server internals.
	if src.Counters != nil {
		pw.Family(MetricToolCalls, "Tool calls by tool and outcome (ok, error, failed).", promtext.Counter)
		for _, c := range src.Counters.Snapshot(MetricToolCalls) {
			pw.Sample(MetricToolCalls, c.Labels, c.Value)
		}
	}
	if src.Jobs != nil {
		if list, _, err := src.Jobs.List(0, ""); err == nil {
			type key struct{ kind, status string }
			counts := map[key]int{}
			for _, j := range list {
				counts[key{string(j.Kind), string(j.Status)}]++
			}
			keys := make([]key, 0, len(counts))
			for k := range counts {
				keys = append(keys, k)
			}
			sort.Slice(keys, func(i, j int) bool {
				if keys[i].kind != keys[j].kind {
					return keys[i].kind < keys[j].kind
				}
				return keys[i].status < keys[j].status
			})
			pw.Family("homebridge_mcp_jobs", "Jobs kept by the job runner, by kind and status.", promtext.Gauge)
			for _, k := range keys {
				pw.Sample("homebridge_mcp_jobs", []promtext.Label{l("kind", k.kind), l("status", k.status)}, float64(counts[k]))
			}
		}
	}
	if src.Alerts != nil {
		counts := map[string]int{}
		for _, a := range src.Alerts.Active() {
			counts[a.Rule]++
		}
		rules := make([]string, 0, len(counts))
		for r := range counts {
			rules = append(rules, r)
		}
		sort.Strings(rules)
		pw.Family("homebridge_mcp_alerts_active", "Active watchdog alerts by rule.", promtext.Gauge)
		for _, r := range rules {
			pw.Sample("homebridge_mcp_alerts_active", []promtext.Label{l("rule", r)}, float64(counts[r]))
		}
	}
	pw.Family("homebridge_mcp_scrape_ok", "Whether every Homebridge UI call of this scrape succeeded.", promtext.Gauge)
	pw.Sample("homebridge_mcp_scrape_ok", nil, scrapeOK)
	return pw.Err()
}

// metricValue is a characteristic value as a number: numbers as they are,
// booleans as 0 or 1; anything else is not a metric.
func metricValue(v any) (float64, bool) {
	switch t := v.(type) {
	case float64:
		return t, true
	case int:
		return float64(t), true
	case int64:
		return float64(t), true
	case bool:
		return boolGauge(t), true
	}
	return 0, false
}

// latestHostSamples is the newest value of each host metric in the last 15
// minutes.
func latestHostSamples(s recorder.Scanner, now time.Time) map[string]float64 {
	out := map[string]float64{}
	_ = s.Scan(now.Add(-15*time.Minute), now.Add(time.Minute), func(r recorder.Record) bool {
		if r.Kind == recorder.KindValue && r.ID == recorder.HostID {
			if v, ok := metricValue(r.Value); ok {
				out[r.Type] = v
			}
		}
		return true
	})
	return out
}
