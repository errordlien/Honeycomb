package docker

import (
	"encoding/json"
	"testing"
)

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

func TestCounters(t *testing.T) {
	var raw rawCounters
	if err := json.Unmarshal([]byte(`{
		"cpu_stats": {"cpu_usage": {"total_usage": 7}, "system_cpu_usage": 90, "online_cpus": 4},
		"memory_stats": {"usage": 300, "limit": 1000, "stats": {"inactive_file": 100}},
		"networks": {"eth0": {"rx_bytes": 5, "tx_bytes": 6}, "eth1": {"rx_bytes": 10, "tx_bytes": 20}},
		"blkio_stats": {"io_service_bytes_recursive": [
			{"major": 8, "op": "read", "value": 1}, {"major": 8, "op": "write", "value": 2},
			{"major": 9, "op": "Read", "value": 10}, {"major": 9, "op": "Write", "value": 20}, {"major": 9, "op": "Total", "value": 30}]}
	}`), &raw); err != nil {
		t.Fatal(err)
	}
	want := Counters{CPU: 7, System: 90, Cores: 4, MemBytes: 200, MemLimit: 1000, NetIn: 15, NetOut: 26, DiskRead: 11, DiskWrite: 22}
	if got := raw.counters(); got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
	// A stopped container, and a kernel that doesn't count disk use.
	raw = rawCounters{}
	if err := json.Unmarshal([]byte(`{"cpu_stats": {}, "memory_stats": {}, "blkio_stats": {"io_service_bytes_recursive": null}}`), &raw); err != nil {
		t.Fatal(err)
	}
	if got := raw.counters(); got != (Counters{Cores: 1}) {
		t.Errorf("nothing there: %+v", got)
	}
}
