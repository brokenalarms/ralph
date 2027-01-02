package testutil

import (
	"sync"

	"github.com/brokenalarms/ralph/internal/tasks"
)

// StubBackend implements tasks.Backend for testing without shelling out to
// bd or reading plan files. Configure fields to control task state.
type StubBackend struct {
	Remaining              int
	Completed              int
	Total                  int
	NextTask               string
	NextID                 string
	NextPriority           *int
	BackendLabel           string
	Description            string
	Acceptance             string
	FullContext            string
	SkippedTask            string
	SkipReason             string
	SkipDetail             string
	ReopenedTask           string
	ResumeIDSet            string                          // last value passed to SetResumeTaskID
	HasRemainingResult     *bool                           // when non-nil, HasRemaining returns this value instead of Remaining > 0
	OpenDependents         []string                        // returned by GetOpenDependents for any task
	InProgressTasks        []tasks.TaskInfo                // returned by ListInProgressByAssignee for any assignee
	AllInProgressTasks     []tasks.TaskInfo                // returned by ListAllInProgress
	OpenList               string                          // returned by ListOpen
	ReadyList              string                          // returned by ListReady
	OpenListErr            error                           // when non-nil, ListOpen returns this error
	ReadyListErr           error                           // when non-nil, ListReady returns this error
	ClosedTasks            []tasks.ClosedTaskInfo          // returned by ListClosed
	ClosedTasksErr         error                           // when non-nil, ListClosed returns this error
	OpenByAssignee         map[string][]tasks.OpenTaskInfo // returned by ListOpenByAssignee, keyed by assignee
	OpenByAssigneeErr      error                           // when non-nil, ListOpenByAssignee returns this error
	OpenWithExternalRef    []tasks.ExternalRefTask         // returned by ListOpenWithExternalRef
	OpenWithExternalRefErr error                           // when non-nil, ListOpenWithExternalRef returns this error
	ExternalRefs           []tasks.ExternalRefInfo         // returned by ListExternalRefs
	ExternalRefsErr        error                           // when non-nil, ListExternalRefs returns this error
	FiledFollowUps         []tasks.FollowUp                // every follow-up passed to FileFollowUp, in order
}

func (s *StubBackend) Init() error { return nil }
func (s *StubBackend) HasRemaining() (bool, error) {
	if s.HasRemainingResult != nil {
		return *s.HasRemainingResult, nil
	}
	return s.Remaining > 0, nil
}
func (s *StubBackend) CountCompleted() (int, error)   { return s.Completed, nil }
func (s *StubBackend) CountRemaining() (int, error)   { return s.Remaining, nil }
func (s *StubBackend) CountTotal() (int, error)       { return s.Total, nil }
func (s *StubBackend) GetNextTask() (string, error)   { return s.NextTask, nil }
func (s *StubBackend) GetNextTaskID() (string, error) { return s.NextID, nil }
func (s *StubBackend) GetNextTaskInfo() (tasks.TaskInfo, error) {
	return tasks.TaskInfo{ID: s.NextID, Title: s.NextTask, Priority: s.NextPriority}, nil
}
func (s *StubBackend) HasTasks() (bool, error)        { return s.Total > 0, nil }
func (s *StubBackend) CloseTask(string, string) error { return nil }
func (s *StubBackend) ClaimTask(string) error         { return nil }
func (s *StubBackend) SkipTask(id string, reason tasks.SkipReason, detail string) error {
	s.SkippedTask = id
	s.SkipReason = string(reason)
	s.SkipDetail = detail
	return nil
}
func (s *StubBackend) FileFollowUp(f tasks.FollowUp) error {
	s.FiledFollowUps = append(s.FiledFollowUps, f)
	return nil
}
func (s *StubBackend) SetResumeTaskID(id string) {
	s.ResumeIDSet = id
}
func (s *StubBackend) ReopenTask(id string) error              { s.ReopenedTask = id; return nil }
func (s *StubBackend) SetState(_, _, _, _ string) error        { return nil }
func (s *StubBackend) GetState(_, _ string) (string, error)    { return "", nil }
func (s *StubBackend) ExecutionInstructions() (string, error)  { return "", nil }
func (s *StubBackend) GetDescription(_ string) (string, error) { return s.Description, nil }
func (s *StubBackend) GetAcceptance(_ string) (string, error)  { return s.Acceptance, nil }
func (s *StubBackend) GetFullContext(_ string) (string, error) { return s.FullContext, nil }
func (s *StubBackend) ProjectContext() (string, error)         { return "", nil }
func (s *StubBackend) GetExternalRef(_ string) (string, error) { return "", nil }
func (s *StubBackend) SetExternalRef(_, _ string) error        { return nil }
func (s *StubBackend) AppendNotes(_, _ string) error           { return nil }
func (s *StubBackend) SetMetadata(_, _, _ string) error        { return nil }
func (s *StubBackend) GetMetadata(_, _ string) (string, error) { return "", nil }
func (s *StubBackend) GetOpenDependents(_ string) ([]string, error) {
	return s.OpenDependents, nil
}

func (s *StubBackend) ListInProgressByAssignee(_ string) ([]tasks.TaskInfo, error) {
	return s.InProgressTasks, nil
}

func (s *StubBackend) ListAllInProgress() ([]tasks.TaskInfo, error) {
	return s.AllInProgressTasks, nil
}

func (s *StubBackend) IsReady(_ string) (bool, error) { return true, nil }

func (s *StubBackend) ListOpen() (string, error)  { return s.OpenList, s.OpenListErr }
func (s *StubBackend) ListReady() (string, error) { return s.ReadyList, s.ReadyListErr }

func (s *StubBackend) ListClosed() ([]tasks.ClosedTaskInfo, error) {
	return s.ClosedTasks, s.ClosedTasksErr
}

func (s *StubBackend) ListOpenByAssignee(assignee string) ([]tasks.OpenTaskInfo, error) {
	return s.OpenByAssignee[assignee], s.OpenByAssigneeErr
}

func (s *StubBackend) ListOpenWithExternalRef() ([]tasks.ExternalRefTask, error) {
	return s.OpenWithExternalRef, s.OpenWithExternalRefErr
}

func (s *StubBackend) ListExternalRefs() ([]tasks.ExternalRefInfo, error) {
	return s.ExternalRefs, s.ExternalRefsErr
}

func (s *StubBackend) Label() string {
	if s.BackendLabel != "" {
		return s.BackendLabel
	}
	return "beads"
}

// MutableBackend extends StubBackend with mutex-protected reads for
// simulating task transitions mid-run. All shared fields live on the
// embedded StubBackend; only Metadata and ExternalRefs are additions.
type MutableBackend struct {
	StubBackend
	mu           sync.Mutex
	Metadata     map[string]map[string]string
	ExternalRefs map[string]string
}

func (m *MutableBackend) HasRemaining() (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.Remaining > 0, nil
}
func (m *MutableBackend) CountCompleted() (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.Completed, nil
}
func (m *MutableBackend) CountRemaining() (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.Remaining, nil
}
func (m *MutableBackend) CountTotal() (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.Total, nil
}
func (m *MutableBackend) GetNextTask() (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.NextTask, nil
}
func (m *MutableBackend) GetNextTaskID() (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.NextID, nil
}
func (m *MutableBackend) GetNextTaskInfo() (tasks.TaskInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return tasks.TaskInfo{ID: m.NextID, Title: m.NextTask, Priority: m.NextPriority}, nil
}
func (m *MutableBackend) HasTasks() (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.Total > 0, nil
}
func (m *MutableBackend) GetDescription(_ string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.Description, nil
}
func (m *MutableBackend) GetExternalRef(id string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.ExternalRefs != nil {
		return m.ExternalRefs[id], nil
	}
	return "", nil
}
func (m *MutableBackend) GetMetadata(id, key string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Metadata != nil {
		if keys, ok := m.Metadata[id]; ok {
			return keys[key], nil
		}
	}
	return "", nil
}

func (m *MutableBackend) SetMetadata(id, key, value string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Metadata == nil {
		m.Metadata = make(map[string]map[string]string)
	}
	if m.Metadata[id] == nil {
		m.Metadata[id] = make(map[string]string)
	}
	m.Metadata[id][key] = value
	return nil
}

// Lock exposes the mutex for tests that need to modify fields atomically.
func (m *MutableBackend) Lock()   { m.mu.Lock() }
func (m *MutableBackend) Unlock() { m.mu.Unlock() }

// TrackingBackend extends MutableBackend to record CloseTask and SkipTask calls.
type TrackingBackend struct {
	MutableBackend
	CloseErr     error // injected error for CloseTask
	ClosedIDs    []string
	CloseReasons []string
	CloseMu      sync.Mutex
	SkippedIDs   []string
	SkipReasons  []string
	SkipDetails  []string
	SkipMu       sync.Mutex
}

func (t *TrackingBackend) CloseTask(id string, reason string) error {
	t.CloseMu.Lock()
	t.ClosedIDs = append(t.ClosedIDs, id)
	t.CloseReasons = append(t.CloseReasons, reason)
	err := t.CloseErr
	t.CloseMu.Unlock()
	return err
}

func (t *TrackingBackend) SkipTask(id string, reason tasks.SkipReason, detail string) error {
	t.SkipMu.Lock()
	t.SkippedIDs = append(t.SkippedIDs, id)
	t.SkipReasons = append(t.SkipReasons, string(reason))
	t.SkipDetails = append(t.SkipDetails, detail)
	t.SkipMu.Unlock()
	return nil
}
