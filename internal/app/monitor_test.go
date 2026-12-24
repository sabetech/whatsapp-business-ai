package app

import (
	"context"
	"errors"
	"net"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"opk-whatsapp-ai/internal/agent"
	"opk-whatsapp-ai/internal/config"
	"opk-whatsapp-ai/internal/datasource"
	"opk-whatsapp-ai/internal/tools"
	"opk-whatsapp-ai/internal/users"
)

// readyOrg returns a connected organization with the given runtime.
func readyOrg(id string, rt *runtime) *Org {
	o := &Org{ID: id, firstTry: make(chan struct{})}
	o.rt.Store(rt)
	o.available.Store(true)
	return o
}

// fastMonitor shortens the monitoring intervals for one test.
func fastMonitor(t *testing.T) {
	t.Helper()
	saved := []time.Duration{connectTimeout, retryMin, retryMax, checkInterval, checkTimeout}
	connectTimeout, retryMin, retryMax = time.Second, 10*time.Millisecond, 20*time.Millisecond
	checkInterval, checkTimeout = 10*time.Millisecond, time.Second
	t.Cleanup(func() {
		connectTimeout, retryMin, retryMax, checkInterval, checkTimeout = saved[0], saved[1], saved[2], saved[3], saved[4]
	})
}

// closedPort returns a local address nothing listens on.
func closedPort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_, port, _ := net.SplitHostPort(l.Addr().String())
	l.Close()
	p, _ := strconv.Atoi(port)
	return p
}

// An organization whose database is down at startup is created anyway,
// keeps retrying, and refuses its own requests at once.
func TestOrgStartsWithoutItsDataSource(t *testing.T) {
	fastMonitor(t)
	org, err := NewOrg(config.OrgConfig{
		ID: "school", Profile: "smartschool", DataSource: "mysql",
		MySQLHost: "127.0.0.1", MySQLPort: closedPort(t), MySQLDatabase: "x", MySQLUser: "u",
		Location: time.UTC, WhatsAppPhoneNumberID: "222", WhatsAppAccessToken: "tok",
	}, nil, "v24.0")
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { org.Monitor(ctx); close(done) }()

	select {
	case <-org.FirstAttempt():
	case <-time.After(5 * time.Second):
		t.Fatal("no first connection attempt")
	}
	if org.Available() {
		t.Fatal("available without a database")
	}
	if _, err := org.FindByPhone(context.Background(), "233200000000"); !errors.Is(err, datasource.ErrUnavailable) {
		t.Errorf("FindByPhone err = %v", err)
	}
	if _, err := org.RunForCaller(context.Background(), "hi", agent.Caller{}); !errors.Is(err, datasource.ErrUnavailable) {
		t.Errorf("Run err = %v", err)
	}
	if _, err := org.AgentFor(&users.User{Kind: users.KindStaff}); !errors.Is(err, datasource.ErrUnavailable) {
		t.Errorf("AgentFor err = %v", err)
	}
	if err := org.Health(context.Background()); err == nil {
		t.Error("health ok without a database")
	}

	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Monitor did not stop")
	}
}

type flakySource struct {
	datasource.Source
	down atomic.Bool
}

func (f *flakySource) Kind() string { return "fake" }

func (f *flakySource) Health(context.Context) error {
	if f.down.Load() {
		return errors.New("connection refused")
	}
	return nil
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting until %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// A connected organization whose source goes down is marked unavailable,
// then available again when it is back.
func TestOrgMarkedDownAndBackUp(t *testing.T) {
	fastMonitor(t)
	src := &flakySource{}
	a := agent.New(nil, tools.NewRegistry(), time.UTC, "", "")
	org := readyOrg("opk", &runtime{source: src, agent: a})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { org.Monitor(ctx); close(done) }()
	defer func() { cancel(); <-done }()

	src.down.Store(true)
	waitFor(t, "marked unavailable", func() bool { return !org.Available() })
	if _, err := org.Agent(); !errors.Is(err, datasource.ErrUnavailable) {
		t.Errorf("Agent err = %v", err)
	}

	src.down.Store(false)
	waitFor(t, "available again", org.Available)
	if got, err := org.Agent(); err != nil || got != a {
		t.Errorf("Agent = %v, %v", got, err)
	}
}

// A WhatsApp number on a data source without a user directory is a
// configuration mistake, reported at once.
func TestNewOrgRejectsWhatsAppWithoutUsers(t *testing.T) {
	_, err := NewOrg(config.OrgConfig{
		ID: "shop", DataSource: "mysql", WhatsAppPhoneNumberID: "1", WhatsAppAccessToken: "t",
	}, nil, "v24.0")
	if err == nil {
		t.Error("accepted")
	}
}
