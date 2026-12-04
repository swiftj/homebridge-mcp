package main

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"time"

	"github.com/swiftj/homebridge-mcp/internal/hbui"
	"github.com/swiftj/homebridge-mcp/internal/mcpserver"
	"github.com/swiftj/homebridge-mcp/internal/promtext"
	"github.com/swiftj/homebridge-mcp/internal/recorder"
)

// historyDirName is the recorder's directory under -data-dir.
const historyDirName = "history"

// startRecorder opens the history store and runs the recorder in the
// background until ctx ends. The returned stop ends it and waits (up to 5
// seconds) for its stop record.
func startRecorder(ctx context.Context, s *settings, ui *hbui.Client, live *mcpserver.LiveHub, counters *promtext.Counters, log *slog.Logger) (*recorder.Store, func(), error) {
	store, err := recorder.OpenStore(filepath.Join(s.dataDir, historyDirName), recorder.StoreOptions{Days: s.historyDays})
	if err != nil {
		return nil, nil, fmt.Errorf("recorder history: %w (set -data-dir to a directory this user can write, or -recorder=false)", err)
	}
	storage := storagePath(ctx, s, ui)
	cfg := recorder.Config{
		Store: store,
		Dial: func(ctx context.Context, namespace string) (recorder.Socket, error) {
			c, err := ui.DialSocket(ctx, namespace)
			if err != nil {
				return nil, err // never a typed nil in the interface
			}
			return c, nil
		},
		Source:      ui,
		Interval:    s.recordInterval,
		StoragePath: storage,
		LogPath:     filepath.Join(storage, "homebridge.log"),
		OnChange:    live.Notify,
		OnPoll:      mcpserver.RecorderPollCounter(counters),
		Logger:      log.With("component", "recorder"),
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := recorder.Run(ctx, cfg); err != nil {
			log.Error("recorder stopped", "err", err)
		}
	}()
	log.Info("recorder on", "history", filepath.Join(s.dataDir, historyDirName), "days", s.historyDays, "storage", storage)
	return store, func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
		}
	}, nil
}

// storagePath is the Homebridge storage directory as the Homebridge UI
// reports it, or else the directory of its key file (/var/lib/homebridge
// on the apt install).
func storagePath(ctx context.Context, s *settings, ui *hbui.Client) string {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if info, err := ui.ServerInformation(ctx); err == nil {
		if p, _ := info["homebridgeStoragePath"].(string); filepath.IsAbs(p) {
			return filepath.Clean(p)
		}
	}
	return filepath.Dir(s.uiSecretsFile)
}
