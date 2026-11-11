// Package storetest provides an isolated Postgres schema per test and a tiny
// in-process fleet for driving rollouts end to end.
package storetest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/url"
	"os"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/wallaceandrew9331-create/ota-rollout/controller/internal/store"
)

// DSN returns a connection string bound to a fresh schema, or skips the test
// when TEST_DATABASE_URL is unset.
func DSN(t testing.TB) string {
	t.Helper()
	base := os.Getenv("TEST_DATABASE_URL")
	if base == "" {
		t.Skip("TEST_DATABASE_URL not set; skipping Postgres test")
	}
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	schema := "t_" + hex.EncodeToString(b)
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, base)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer func() { _ = conn.Close(ctx) }()
	if _, err := conn.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		c, err := pgx.Connect(context.Background(), base)
		if err == nil {
			_, _ = c.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE")
			_ = c.Close(context.Background())
		}
	})
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	return u.String()
}

// New returns a migrated store on a fresh schema.
func New(t testing.TB, dsn string) *store.Store {
	t.Helper()
	st, err := store.New(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := st.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	return st
}

// Behavior is what a firmware version does to a device on each check-in.
type Behavior int

const (
	Healthy   Behavior = iota
	CrashLoop          // one unexpected reboot per check-in
	Brick              // never comes back after being told to install
)

// Fleet is a set of fake devices that follow their desired version.
type Fleet struct {
	mu       sync.Mutex
	Store    *store.Store
	Devices  map[string]*Device
	Behavior map[string]Behavior // by firmware version
}

// Device is one fake device.
type Device struct {
	ID      string
	Version string
	Crashes int64
	Ops     int64
	Dead    bool
}

// NewFleet creates n devices on version.
func NewFleet(st *store.Store, n int, version string) *Fleet {
	f := &Fleet{Store: st, Devices: map[string]*Device{}, Behavior: map[string]Behavior{}}
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("dev-%04d", i)
		f.Devices[id] = &Device{ID: id, Version: version}
	}
	return f
}

// Checkin reports every live device and applies the returned instructions.
func (f *Fleet) Checkin(t testing.TB) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	var reports []store.DeviceReport
	for _, d := range f.Devices {
		if d.Dead {
			continue
		}
		if f.Behavior[d.Version] == CrashLoop {
			d.Crashes++
		}
		d.Ops += 10
		reports = append(reports, store.DeviceReport{ID: d.ID, Version: d.Version, Crashes: d.Crashes, Ops: d.Ops})
	}
	desired, err := f.Store.Checkin(context.Background(), reports)
	if err != nil {
		t.Fatalf("checkin: %v", err)
	}
	for id, v := range desired {
		d := f.Devices[id]
		if d.Version == v {
			continue
		}
		if f.Behavior[v] == Brick {
			d.Dead = true
			continue
		}
		d.Version = v
	}
}

// Versions counts devices per version (dead devices under "dead").
func (f *Fleet) Versions() map[string]int {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]int{}
	for _, d := range f.Devices {
		if d.Dead {
			out["dead"]++
		} else {
			out[d.Version]++
		}
	}
	return out
}
