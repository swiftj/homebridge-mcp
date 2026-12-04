package mcpserver

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/swiftj/homebridge-mcp/internal/hbui"
)

func backupStrPtr(s string) *string { return &s }

func TestListBackups(t *testing.T) {
	// Shaped as the Homebridge UI answers, sorted by id: two instances share
	// the folder, so id order is not time order.
	hb := &fakeHomebridge{backups: []map[string]any{
		{"id": "0E1234.1764720000000", "instanceId": "0E1234", "timestamp": "2025-12-03T00:00:00.000Z",
			"fileName": "homebridge-backup-0E1234.1764720000000.tar.gz", "size": "12.3", "maxBackupSize": 1024.0, "maxBackupSizeText": "1GB"},
		{"id": "0E1234.1764633600000", "instanceId": "0E1234", "timestamp": "2025-12-02T00:00:00.000Z",
			"fileName": "homebridge-backup-0E1234.1764633600000.tar.gz", "size": "0.0"},
		{"id": "0A9999.1764806400000", "instanceId": "0A9999", "timestamp": "2025-12-04T00:00:00.000Z",
			"fileName": "homebridge-backup-0A9999.1764806400000.tar.gz", "size": 7.5},
		{"id": "0A9999.1764500000000", "size": "n/a"},
	}}
	cs := connect(t, hb)
	tool := toolByName(t, cs, "list_backups")
	wantReadOnly(t, tool, true)
	if props := configInputProps(t, tool); len(props) != 0 {
		t.Errorf("inputs = %v, want none", props)
	}

	res := call(t, cs, "list_backups", nil)
	var got instanceBackupList
	structured(t, res, &got)
	f := func(x float64) *float64 { return &x }
	want := instanceBackupList{Backups: []instanceBackup{
		{ID: "0A9999.1764806400000", Timestamp: backupStrPtr("2025-12-04T00:00:00.000Z"), FileName: backupStrPtr("homebridge-backup-0A9999.1764806400000.tar.gz"), SizeMB: f(7.5)},
		{ID: "0E1234.1764720000000", Timestamp: backupStrPtr("2025-12-03T00:00:00.000Z"), FileName: backupStrPtr("homebridge-backup-0E1234.1764720000000.tar.gz"), SizeMB: f(12.3)},
		{ID: "0E1234.1764633600000", Timestamp: backupStrPtr("2025-12-02T00:00:00.000Z"), FileName: backupStrPtr("homebridge-backup-0E1234.1764633600000.tar.gz"), SizeMB: f(0)},
		{ID: "0A9999.1764500000000"},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("structured = %+v\nwant %+v", got, want)
	}
	// The text block is the bare array.
	var fromText []instanceBackup
	if err := json.Unmarshal([]byte(text(res)), &fromText); err != nil || !reflect.DeepEqual(fromText, want.Backups) {
		t.Errorf("text = %s (%v), want the bare list", text(res), err)
	}
	if !strings.Contains(text(res), `"sizeMB":12.3`) || !strings.Contains(text(res), `"sizeMB":null`) {
		t.Errorf("sizeMB not a number or null: %s", text(res))
	}
	for _, field := range []string{"instanceId", "maxBackupSize", `"size"`} {
		if strings.Contains(text(res), field) {
			t.Errorf("text carries %s: %s", field, text(res))
		}
	}
}

func TestListBackupsEmptyAndErrors(t *testing.T) {
	hb := &fakeHomebridge{}
	res := call(t, connect(t, hb), "list_backups", nil)
	var got instanceBackupList
	structured(t, res, &got)
	if got.Backups == nil || len(got.Backups) != 0 || text(res) != "[]" {
		t.Errorf("empty: %+v, text %s", got, text(res))
	}

	hb = &fakeHomebridge{backups: []map[string]any{{"id": 42.0, "timestamp": nil, "fileName": 7.0, "size": "NaN"}, nil}}
	structured(t, call(t, connect(t, hb), "list_backups", nil), &got)
	if want := []instanceBackup{{ID: "42", FileName: backupStrPtr("7")}}; !reflect.DeepEqual(got.Backups, want) {
		t.Errorf("odd entry = %+v, want %+v", got.Backups, want)
	}

	hb = &fakeHomebridge{backupsErr: &hbui.APIError{Status: 403, Method: "GET", Path: "/api/backup/scheduled-backups", Body: "Forbidden resource"}}
	wantError(t, call(t, connect(t, hb), "list_backups", nil),
		"Error listing backups: the Homebridge UI refused the request because the account homebridge-mcp signs in with "+
			"is not a Homebridge UI administrator; give that user admin rights in the Homebridge UI "+
			"(Homebridge API error 403 GET /api/backup/scheduled-backups: Forbidden resource)")

	hb = &fakeHomebridge{backupsErr: &hbui.APIError{Status: 500, Method: "GET", Path: "/api/backup/scheduled-backups", Body: "EACCES"}}
	wantError(t, call(t, connect(t, hb), "list_backups", nil),
		"Error listing backups: Homebridge API error 500 GET /api/backup/scheduled-backups: EACCES")

	hb = &fakeHomebridge{backupsErr: errors.New("timeout")}
	wantError(t, call(t, connect(t, hb), "list_backups", nil), "Error listing backups: timeout")
}
