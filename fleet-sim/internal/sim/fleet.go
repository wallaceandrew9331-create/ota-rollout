package sim

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"sync"
	"time"
)

// Config sizes and paces the fleet.
type Config struct {
	Devices        int
	InitialVersion string
	HWBFraction    float64 // share of devices on hardware revision B
	ShardSize      int     // devices per check-in batch (think: one ground gateway)
	Tick           time.Duration
	ReportEvery    time.Duration
	Seed           uint64
	ControllerURL  string
}

// Stats is a point-in-time fleet summary.
type Stats struct {
	ByPhase       map[string]int
	ByVersion     map[string]int
	CheckinOK     int64
	CheckinFailed int64
	LastLatency   time.Duration
}

// Fleet runs devices in shards; each shard goroutine owns its devices, so
// device state needs no locking.
type Fleet struct {
	cfg    Config
	env    Env
	client *http.Client
	log    *slog.Logger
	shards [][]*Device

	mu    sync.Mutex
	stats []Stats // per shard
}

// NewFleet builds the devices deterministically from cfg.Seed.
func NewFleet(cfg Config, env Env, log *slog.Logger) *Fleet {
	rng := rand.New(rand.NewPCG(cfg.Seed, 1))
	f := &Fleet{cfg: cfg, env: env, log: log, client: &http.Client{Timeout: 10 * time.Second}}
	var shard []*Device
	for i := 0; i < cfg.Devices; i++ {
		id := fmt.Sprintf("dev-%05d", i)
		hw := "A"
		if rng.Float64() < cfg.HWBFraction {
			hw = "B"
		}
		h := fnv.New64a()
		_, _ = h.Write([]byte(id))
		shard = append(shard, NewDevice(id, hw, cfg.InitialVersion, cfg.Seed^h.Sum64()))
		if len(shard) == cfg.ShardSize {
			f.shards = append(f.shards, shard)
			shard = nil
		}
	}
	if len(shard) > 0 {
		f.shards = append(f.shards, shard)
	}
	f.stats = make([]Stats, len(f.shards))
	return f
}

// Run simulates until ctx is cancelled.
func (f *Fleet) Run(ctx context.Context) {
	start := time.Now()
	var wg sync.WaitGroup
	for i := range f.shards {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			// Stagger shards so check-ins spread across the report interval.
			offset := time.Duration(int64(f.cfg.ReportEvery) * int64(i) / int64(len(f.shards)))
			select {
			case <-ctx.Done():
				return
			case <-time.After(offset):
			}
			f.runShard(ctx, i, start)
		}(i)
	}
	wg.Wait()
}

type report struct {
	ID      string `json:"id"`
	HWRev   string `json:"hw_rev"`
	Version string `json:"version"`
	BootID  string `json:"boot_id"`
	Crashes int64  `json:"crashes"`
	Errors  int64  `json:"errors"`
	Ops     int64  `json:"ops"`
}

func (f *Fleet) runShard(ctx context.Context, i int, start time.Time) {
	devices := f.shards[i]
	t := time.NewTicker(f.cfg.Tick)
	defer t.Stop()
	last := time.Since(start).Seconds()
	nextReport := last
	for {
		now := time.Since(start).Seconds()
		dt := now - last
		last = now
		for _, d := range devices {
			d.Step(now, dt, f.env)
		}
		var st Stats
		if now >= nextReport {
			nextReport = now + f.cfg.ReportEvery.Seconds()
			lat, err := f.checkin(ctx, now, devices)
			if err != nil {
				st.CheckinFailed = 1
				if ctx.Err() == nil {
					f.log.Warn("checkin failed", "shard", i, "err", err)
				}
			} else {
				st.CheckinOK, st.LastLatency = 1, lat
			}
		}
		f.record(i, devices, st)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (f *Fleet) checkin(ctx context.Context, now float64, devices []*Device) (time.Duration, error) {
	var batch []report
	for _, d := range devices {
		if d.Reachable() {
			batch = append(batch, report{ID: d.ID, HWRev: d.HWRev, Version: d.Version(), BootID: d.BootID(),
				Crashes: d.Crashes, Errors: d.Errors, Ops: d.Ops})
		}
	}
	if len(batch) == 0 {
		return 0, nil
	}
	body, _ := json.Marshal(map[string]any{"devices": batch})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, f.cfg.ControllerURL+"/v1/checkins", bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	t0 := time.Now()
	resp, err := f.client.Do(req)
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("controller returned %s", resp.Status)
	}
	var out struct {
		Desired map[string]string `json:"desired"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return 0, err
	}
	lat := time.Since(t0)
	for _, d := range devices {
		if want, ok := out.Desired[d.ID]; ok {
			d.SetDesired(now, want)
		}
	}
	return lat, nil
}

func (f *Fleet) record(i int, devices []*Device, delta Stats) {
	st := Stats{ByPhase: map[string]int{}, ByVersion: map[string]int{}}
	for _, d := range devices {
		st.ByPhase[d.Phase().String()]++
		st.ByVersion[d.Version()]++
	}
	f.mu.Lock()
	prev := f.stats[i]
	st.CheckinOK = prev.CheckinOK + delta.CheckinOK
	st.CheckinFailed = prev.CheckinFailed + delta.CheckinFailed
	st.LastLatency = prev.LastLatency
	if delta.CheckinOK > 0 {
		st.LastLatency = delta.LastLatency
	}
	f.stats[i] = st
	f.mu.Unlock()
}

// Snapshot aggregates shard stats.
func (f *Fleet) Snapshot() Stats {
	out := Stats{ByPhase: map[string]int{}, ByVersion: map[string]int{}}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, s := range f.stats {
		for k, v := range s.ByPhase {
			out.ByPhase[k] += v
		}
		for k, v := range s.ByVersion {
			out.ByVersion[k] += v
		}
		out.CheckinOK += s.CheckinOK
		out.CheckinFailed += s.CheckinFailed
		if s.LastLatency > out.LastLatency {
			out.LastLatency = s.LastLatency
		}
	}
	return out
}
