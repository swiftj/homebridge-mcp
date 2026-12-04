package recorder

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"syscall"

	"github.com/swiftj/homebridge-mcp/internal/hbui"
)

// osHost is the real HostStat.
type osHost struct{}

// Disk reports the bytes available to unprivileged users and the size of
// the file system holding path. Statfs_t.Bsize is int64 on linux and
// uint32 on darwin; both convert to uint64 without loss.
func (osHost) Disk(path string) (free, total uint64, err error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, 0, err
	}
	bsize := uint64(st.Bsize)
	return uint64(st.Bavail) * bsize, uint64(st.Blocks) * bsize, nil
}

func (osHost) FileSize(path string) (int64, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	return fi.Size(), nil
}

// sample writes one set of host samples. Each part that fails or is
// missing is skipped.
func (r *recorder) sample(ctx context.Context) {
	var recs []Record
	add := func(metric string, v float64) {
		recs = append(recs, Record{Kind: KindValue, ID: HostID, Type: metric, Value: v})
	}

	if cpu, err := r.metric(ctx, hbui.MetricCPU); err != nil {
		r.log.Debug("recorder: reading cpu metric", "err", err)
	} else {
		if n, ok := jsonNumber(jsonField(cpu, "currentLoad")); ok {
			add(HostCPULoad, n)
		}
		// systeminformation reports -1 when it cannot read the sensor.
		if n, ok := jsonNumber(jsonField(jsonField(cpu, "cpuTemperature"), "main")); ok && n >= 0 {
			add(HostCPUTemp, n)
		}
	}

	if ram, err := r.metric(ctx, hbui.MetricRAM); err != nil {
		r.log.Debug("recorder: reading ram metric", "err", err)
	} else {
		mem := jsonField(ram, "mem")
		if n, ok := jsonNumber(jsonField(mem, "total")); ok && n > 0 {
			add(HostMemTotal, n)
		}
		if n, ok := jsonNumber(jsonField(mem, "available")); ok {
			add(HostMemAvailable, n)
		}
	}

	if r.cfg.StoragePath != "" {
		if free, total, err := r.host.Disk(r.cfg.StoragePath); err != nil {
			r.log.Debug("recorder: reading disk space", "err", err)
		} else {
			add(HostDiskFree, float64(free))
			add(HostDiskTotal, float64(total))
		}
	}
	if r.cfg.LogPath != "" {
		if size, err := r.host.FileSize(r.cfg.LogPath); err != nil {
			r.log.Debug("recorder: reading log size", "err", err)
		} else {
			add(HostLogSize, float64(size))
		}
	}
	r.write(recs...)
}

// metric reads one SystemMetric, decoded.
func (r *recorder) metric(ctx context.Context, m hbui.SystemMetric) (any, error) {
	raw, err := withTimeout(ctx, r.opts.opTimeout, func(ctx context.Context) (json.RawMessage, error) {
		return r.cfg.Source.SystemMetric(ctx, m)
	})
	if err != nil {
		return nil, err
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, err
	}
	return v, nil
}

// jsonField is v[key] when v is a JSON object, else nil.
func jsonField(v any, key string) any {
	m, _ := v.(map[string]any)
	return m[key]
}

// jsonNumber reports whether v is a finite JSON number.
func jsonNumber(v any) (float64, bool) {
	n, ok := v.(float64)
	return n, ok && !math.IsNaN(n) && !math.IsInf(n, 0)
}
