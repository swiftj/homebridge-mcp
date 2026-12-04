package mcpserver

import (
	"github.com/swiftj/homebridge-mcp/internal/changes"
)

// ChangeLog is the change history the write tools record into
// (docs/services.md, Change history and undo). *changes.Store implements
// it; tests use a memory fake.
type ChangeLog interface {
	Record(e changes.Entry, u *changes.Undo) (changes.Entry, error)
	List(q changes.Query) ([]changes.Entry, int, error)
	Get(id string) (changes.Entry, error)
	UndoData(id string) (*changes.Undo, error)
	MarkUndone(id, undoneBy string) error
}

var _ ChangeLog = (*changes.Store)(nil)

// recordChange adds e to the change history, filling in the tool and the
// principal. It returns the entry's id, or "" when history is off. A
// failure to record does not undo or fail the change that already
// happened: it is logged and returned as a note for the result.
func (r *registry) recordChange(tool string, e changes.Entry, u *changes.Undo) (id, note string) {
	if r.opts.Changes == nil {
		return "", ""
	}
	e.Tool = tool
	e.By = r.opts.Principal.Name
	saved, err := r.opts.Changes.Record(e, u)
	if err != nil {
		r.logger.Error("change history write failed", "tool", tool, "err", err)
		return "", "The change was made but could not be recorded in the change history: " + err.Error()
	}
	return saved.ID, ""
}
