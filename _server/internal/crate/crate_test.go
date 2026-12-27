package crate

import (
	"math/rand"
	"os"
	"path/filepath"
	"testing"
)

func TestSLRChromaFixture(t *testing.T) {
	testSLRChroma(t, "testdata")
}

// Also check the deployed data explicitly when running in the runtime workspace.
func TestSLRChromaRuntimeData(t *testing.T) {
	dir := os.Getenv("REPUBG_RUNTIME_API")
	if dir == "" {
		t.Skip("REPUBG_RUNTIME_API not set")
	}
	testSLRChroma(t, filepath.Clean(dir))
}

func testSLRChroma(t *testing.T, dir string) {
	t.Helper()
	table, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	const pool, base, chroma = "itemdesc.14100078", "itemdesc.12012046", "itemdesc.12014049"
	weights := map[string]float64{}
	c := table.Get(pool)
	if c == nil {
		t.Fatal("SLR crate not present")
	}
	for _, s := range c.GoldSlots() {
		for _, r := range s.ItemList {
			if IsGoldReward(r) {
				weights[r.ID] += s.Probability
			}
		}
	}
	if len(weights) != 2 || weights[base] != .009 || weights[chroma] != .004 {
		t.Fatalf("gold pool weights %v", weights)
	}
	for _, tc := range []struct {
		mode   string
		lo, hi int
	}{{DrawModeDefault, 250, 380}, {DrawModeRandomGold, 4700, 5300}, {DrawModeSpecific, 10000, 10000}} {
		rng := rand.New(rand.NewSource(2611))
		hits := 0
		for range 10000 {
			rs, err := table.RollWithMode(pool, tc.mode, chroma, .1, rng)
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range rs {
				if r.ID == chroma && r.IsChroma {
					hits++
				}
			}
		}
		if hits < tc.lo || hits > tc.hi {
			t.Fatalf("%s: %d chroma hits", tc.mode, hits)
		}
	}
}
