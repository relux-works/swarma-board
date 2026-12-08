package model

import "time"

const (
	SchemaVersion    = 2
	MaxElements      = 10000
	MaxResourceBytes = 16 << 20 // 16 MiB
	MaxJSONBytes     = 16 << 20 // 16 MiB
)

type Revision uint64

const (
	TypeEpic  = "epic"
	TypeStory = "story"
	TypeTask  = "task"
	TypeBug   = "bug"
)

const (
	StatusOpen       = "open"
	StatusInProgress = "in_progress"
	StatusReview     = "review"
	StatusBlocked    = "blocked"
	StatusDone       = "done"
	StatusCancelled  = "cancelled"
)

const (
	PriorityLow      = "low"
	PriorityMedium   = "medium"
	PriorityHigh     = "high"
	PriorityCritical = "critical"
)

const (
	ResourceKindFile = "file"
	ResourceKindLink = "link"
)

type ChecklistItem struct {
	Text string `json:"text"`
	Done bool   `json:"done"`
}

type Note struct {
	ID        string    `json:"id"`
	Author    string    `json:"author,omitempty"`
	Text      string    `json:"text"`
	CreatedAt time.Time `json:"created_at"`
}

type Resource struct {
	Name        string    `json:"name"`
	Kind        string    `json:"kind"` // "file" or "link"
	URI         string    `json:"uri,omitempty"`
	SHA256      string    `json:"sha256,omitempty"`
	Size        int64     `json:"size,omitempty"`
	Description string    `json:"description,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
}

type Element struct {
	ID                 string          `json:"id"`
	Type               string          `json:"type"`
	Title              string          `json:"title"`
	Description        string          `json:"description,omitempty"`
	AcceptanceCriteria string          `json:"acceptance_criteria,omitempty"`
	Status             string          `json:"status"`
	Priority           string          `json:"priority"`
	ParentID           string          `json:"parent_id,omitempty"`
	Repo               string          `json:"repo,omitempty"`
	Assignee           string          `json:"assignee,omitempty"`
	Branch             string          `json:"branch,omitempty"`
	CommitSHA          string          `json:"commit_sha,omitempty"`
	Labels             []string        `json:"labels,omitempty"`
	BlockedBy          []string        `json:"blocked_by,omitempty"`
	Checklist          []ChecklistItem `json:"checklist,omitempty"`
	Notes              []Note          `json:"notes,omitempty"`
	Resources          []Resource      `json:"resources,omitempty"`
	CreatedAt          time.Time       `json:"created_at"`
	UpdatedAt          time.Time       `json:"updated_at"`
}

type BoardState struct {
	Project       string            `json:"project"`
	SchemaVersion int               `json:"schema_version"`
	Revision      Revision          `json:"revision"`
	Counters      map[string]uint64 `json:"counters"`
	Elements      []Element         `json:"elements"`
	CreatedAt     time.Time         `json:"created_at"`
	UpdatedAt     time.Time         `json:"updated_at"`
}

type BoardInfo struct {
	Project       string         `json:"project"`
	Mode          string         `json:"mode"` // "local" or "remote"
	Target        string         `json:"target"`
	Revision      Revision       `json:"revision"`
	TotalElements int            `json:"total_elements"`
	ByType        map[string]int `json:"by_type"`
	ByStatus      map[string]int `json:"by_status"`
}

type Snapshot struct {
	Project       string            `json:"project"`
	SchemaVersion int               `json:"schema_version"`
	Revision      Revision          `json:"revision"`
	Counters      map[string]uint64 `json:"counters"`
	Elements      []Element         `json:"elements"`
	Blobs         map[string][]byte `json:"blobs,omitempty"` // key: "<ELEMENT-ID>/<name>"
}

type ListFilter struct {
	Type     string `json:"type,omitempty"`
	Status   string `json:"status,omitempty"`
	ParentID string `json:"parent_id,omitempty"`
	Repo     string `json:"repo,omitempty"`
	Assignee string `json:"assignee,omitempty"`
	Label    string `json:"label,omitempty"`
	Search   string `json:"search,omitempty"`
	Blocked  *bool  `json:"blocked,omitempty"`
}

type CreateInput struct {
	Type               string   `json:"type"`
	Title              string   `json:"title"`
	Description        string   `json:"description,omitempty"`
	AcceptanceCriteria string   `json:"acceptance_criteria,omitempty"`
	Priority           string   `json:"priority,omitempty"`
	ParentID           string   `json:"parent_id,omitempty"`
	Repo               string   `json:"repo,omitempty"`
	Labels             []string `json:"labels,omitempty"`
	BlockedBy          []string `json:"blocked_by,omitempty"`
	Checklist          []string `json:"checklist,omitempty"`
}

type UpdatePatch struct {
	Title              *string  `json:"title,omitempty"`
	Description        *string  `json:"description,omitempty"`
	AcceptanceCriteria *string  `json:"acceptance_criteria,omitempty"`
	Status             *string  `json:"status,omitempty"`
	Priority           *string  `json:"priority,omitempty"`
	ParentID           *string  `json:"parent_id,omitempty"`
	Repo               *string  `json:"repo,omitempty"`
	Assignee           *string  `json:"assignee,omitempty"`
	Branch             *string  `json:"branch,omitempty"`
	CommitSHA          *string  `json:"commit_sha,omitempty"`
	Note               *string  `json:"note,omitempty"`
	NoteAuthor         string   `json:"note_author,omitempty"`
	AddLabels          []string `json:"add_labels,omitempty"`
	RemoveLabels       []string `json:"remove_labels,omitempty"`
}

type ClaimInput struct {
	Assignee string `json:"assignee"`
	Branch   string `json:"branch,omitempty"`
	Note     string `json:"note,omitempty"`
}

type ReleaseInput struct {
	Assignee string `json:"assignee,omitempty"`
	Status   string `json:"status,omitempty"` // "open" (default) or "blocked"
	Note     string `json:"note,omitempty"`
}

type ChecklistAction struct {
	Op    string `json:"op"` // "add", "done", "undo", "rm"
	Text  string `json:"text,omitempty"`
	Index int    `json:"index,omitempty"` // 1-based for done/undo/rm
}

type ResourceInput struct {
	Name        string `json:"name"`
	Kind        string `json:"kind"` // "file" or "link"
	URI         string `json:"uri,omitempty"`
	Description string `json:"description,omitempty"`
}

type PlanOptions struct {
	ScopeID string `json:"scope_id,omitempty"`
	Active  bool   `json:"active,omitempty"`
}

type FrontierOptions struct {
	IncludeAssigned bool   `json:"include_assigned,omitempty"`
	Type            string `json:"type,omitempty"`
	Repo            string `json:"repo,omitempty"`
}

type Edge struct {
	BlockedID string `json:"blocked_id"`
	BlockerID string `json:"blocker_id"`
}

type Cycle struct {
	Members []string `json:"members"`
	Chain   []string `json:"chain"`
	Edges   []Edge   `json:"edges"`
}

type Problem struct {
	ElementID string `json:"element_id"`
	TargetID  string `json:"target_id,omitempty"`
	Reason    string `json:"reason"`
}

type PlanPhase struct {
	Phase    int       `json:"phase"`
	Elements []Element `json:"elements"`
}

type Plan struct {
	ScopeID       string      `json:"scope_id,omitempty"`
	Active        bool        `json:"active"`
	Usable        bool        `json:"usable"`
	TotalElements int         `json:"total_elements"`
	TotalPhases   int         `json:"total_phases"`
	Phases        []PlanPhase `json:"phases"`
	CriticalPath  []string    `json:"critical_path"`
	Cycles        []Cycle     `json:"cycles"`
	Problems      []Problem   `json:"problems"`
}

type FrontierItem struct {
	Element        Element `json:"element"`
	OnCriticalPath bool    `json:"on_critical_path"`
	BlocksCount    int     `json:"blocks_count"`
}

type DiagnoseReport struct {
	Healthy  bool      `json:"healthy"`
	Revision Revision  `json:"revision"`
	Cycles   []Cycle   `json:"cycles"`
	Problems []Problem `json:"problems"`
	Warnings []Problem `json:"warnings"`
}

type ServerVersion struct {
	Product    string `json:"product"`
	Commit     string `json:"commit"`
	APIVersion string `json:"api_version"`
}
