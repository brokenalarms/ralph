package simulator

import "context"

// StubConfig configures NewStub.
type StubConfig struct {
	// AppInstalled says whether the project's app starts out installed, as it
	// would be after an earlier task ran it.
	AppInstalled bool
	ResetErr     error
}

// Stub stands in for a started Simulator in tests of code that consumes one.
// It keeps whether the app is installed, so a test can prove a reset happened
// before some later step by reading AppInstalled at that step.
type Stub struct {
	cfg          StubConfig
	appInstalled bool
}

func NewStub(cfg StubConfig) *Stub {
	return &Stub{cfg: cfg, appInstalled: cfg.AppInstalled}
}

func (s *Stub) ResetApp(_ context.Context) error {
	if s.cfg.ResetErr != nil {
		return s.cfg.ResetErr
	}
	s.appInstalled = false
	return nil
}

// AppInstalled is the stub's inspection point, in the manner of
// git.StubInspector.
func (s *Stub) AppInstalled() bool { return s.appInstalled }
