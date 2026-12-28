package model

import "time"

type SessionKind string

const (
	KindMain     SessionKind = "main"
	KindReview   SessionKind = "review"
	KindSubagent SessionKind = "subagent"
	KindFork     SessionKind = "fork"
	KindUnknown  SessionKind = "unknown"
)

type SessionRef struct {
	Agent         string      `json:"agent"`
	SourceID      string      `json:"source_id"`
	SourcePath    string      `json:"source_path"`
	SourceKind    SessionKind `json:"source_kind"`
	CreatedAt     time.Time   `json:"created_at"`
	UpdatedAt     time.Time   `json:"updated_at,omitempty"`
	Cwd           string      `json:"cwd"`
	Title         string      `json:"title,omitempty"`
	FormatVersion int         `json:"format_version"`
	// DSHRelPath is the path relative to DSH_HOME/sessions (project/session/file).
	DSHRelPath string `json:"-"`
	// DSHCompressed records whether the DSH log is zstd compressed.
	DSHCompressed bool `json:"-"`
	// ParentSession is the source session id declared by a fork header.
	ParentSession string `json:"parent_session,omitempty"`
	// PiOrigin/PiParent are header hints used only for classification.
	HasParent bool `json:"-"`
}

type Message struct {
	ID     string    `json:"id"`
	Role   string    `json:"role"` // user | assistant
	Text   string    `json:"text"`
	Time   time.Time `json:"time"`
	Anchor string    `json:"anchor,omitempty"`
}

type RawSession struct {
	Ref      SessionRef
	Messages []Message
	// IgnoredExportIDs are Pi messages intentionally excluded from the archive
	// (empty-content assistant error retries) that agent-dump still exports.
	IgnoredExportIDs []string
}

type Issue struct {
	Agent string `json:"agent"`
	Path  string `json:"path"`
	Error string `json:"error"`
}

type Inventory struct {
	PiRoot             string
	DshHome            string
	DshHomes           []string
	Pi                 []SessionRef
	DSH                []SessionRef
	Extra              []SessionRef
	Issues             []Issue
	SkippedBlacklisted int
}

func (inv *Inventory) All() []SessionRef {
	out := make([]SessionRef, 0, len(inv.Pi)+len(inv.DSH)+len(inv.Extra))
	out = append(out, inv.Pi...)
	out = append(out, inv.DSH...)
	out = append(out, inv.Extra...)
	return out
}

func CountKinds(refs []SessionRef) map[SessionKind]int {
	out := map[SessionKind]int{}
	for _, r := range refs {
		out[r.SourceKind]++
	}
	return out
}
