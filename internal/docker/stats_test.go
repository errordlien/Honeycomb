package docker

import "testing"

func TestComputeStats(t *testing.T) {
	// 50 ms of a 4-CPU system's 1000 ms: 5% of the system, 20% of one core... times 4 CPUs.
	st := computeStats(150, 100, 2000, 1000, 4, 300<<20, 8<<30, map[string]uint64{"inactive_file": 100 << 20})
	if st.CPUPercent < 19.9 || st.CPUPercent > 20.1 {
		t.Errorf("cpu = %v", st.CPUPercent)
	}
	if st.MemBytes != 200<<20 {
		t.Errorf("memory should leave out the page cache: %d", st.MemBytes)
	}
	if computeStats(100, 100, 1000, 1000, 0, 0, 0, nil).CPUPercent != 0 {
		t.Error("no time passed should be 0%")
	}
}
