package rollout

import "testing"

func TestPlan(t *testing.T) {
	tests := []struct {
		name     string
		n        int
		percents []float64
		want     []int // devices per wave, holdout last
	}{
		{"default fleet", 3000, DefaultWaves, []int{29, 256, 1140, 1425, 150}},
		{"5% exceeds floor", 10000, DefaultWaves, []int{95, 855, 3800, 4750, 500}},
		{"small fleet merges empty waves", 40, DefaultWaves, []int{1, 1, 8, 10, 20}},
		{"single wave", 500, []float64{100}, []int{400, 100}},
		{"two devices", 2, DefaultWaves, []int{1, 1}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ws, err := Plan(tt.n, tt.percents, DefaultHoldout)
			if err != nil {
				t.Fatal(err)
			}
			if len(ws) != len(tt.want) {
				t.Fatalf("got %d waves %+v, want %v", len(ws), ws, tt.want)
			}
			prev, total := 0, 0
			for i, w := range ws {
				if w.Devices != tt.want[i] {
					t.Errorf("wave %d: %d devices, want %d", i, w.Devices, tt.want[i])
				}
				if w.FromRank != prev || w.ToRank-w.FromRank != w.Devices || w.Idx != i {
					t.Errorf("wave %d: bad ranks (%d,%d] after %d", i, w.FromRank, w.ToRank, prev)
				}
				prev = w.ToRank
				total += w.Devices
			}
			if total != tt.n || !ws[len(ws)-1].Holdout {
				t.Fatalf("waves cover %d of %d devices; last holdout=%v", total, tt.n, ws[len(ws)-1].Holdout)
			}
		})
	}
}

func TestValidateWaves(t *testing.T) {
	bad := [][]float64{nil, {}, {50}, {10, 5, 100}, {0, 100}, {10, 10, 100}, {50, 150}}
	for _, p := range bad {
		if ValidateWaves(p) == nil {
			t.Errorf("%v: want error", p)
		}
	}
	if _, err := Plan(1, DefaultWaves, DefaultHoldout); err == nil {
		t.Error("fleet of 1: want error")
	}
}
