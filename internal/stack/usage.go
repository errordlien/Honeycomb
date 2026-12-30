package stack

import (
	"context"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"github.com/errordlien/honeycomb/internal/bridges"
	"github.com/errordlien/honeycomb/internal/docker"
	"github.com/errordlien/honeycomb/internal/render"
	"github.com/errordlien/honeycomb/internal/settings"
)

// ServiceUsage is one row of the Usage page.
type ServiceUsage struct {
	Name    string `json:"name"`
	Title   string `json:"title"`
	Running bool   `json:"running"`
	// CPUPercent is of one core (200 = two cores busy).
	CPUPercent float64 `json:"cpuPercent"`
	MemBytes   uint64  `json:"memBytes"`
	// FileBytes is the service's folder in the data directory; DBBytes its
	// PostgreSQL database.
	FileBytes int64 `json:"fileBytes"`
	DBBytes   int64 `json:"dbBytes"`
}

// Usage is the whole Usage page.
type Usage struct {
	Services []ServiceUsage `json:"services"`
	// MediaBytes is Synapse's media store, part of Synapse's FileBytes.
	MediaBytes int64 `json:"mediaBytes"`
	// DiskFree and DiskTotal are for the disk holding the data directory.
	DiskFree  uint64 `json:"diskFree"`
	DiskTotal uint64 `json:"diskTotal"`
	MemTotal  uint64 `json:"memTotal"`
	Note      string `json:"note,omitempty"`
}

type statser interface {
	Stats(ctx context.Context, id string) (docker.Stats, error)
}

// Usage measures every managed service: CPU and memory from Docker, files
// from the data directory and database sizes from PostgreSQL.
func (m *Manager) Usage(ctx context.Context) Usage {
	s := m.settings.Get()
	all := AllServices(s)
	out := Usage{Services: make([]ServiceUsage, len(all))}
	st, canStat := m.docker.(statser)

	var wg sync.WaitGroup
	var mu sync.Mutex
	for i, svc := range all {
		out.Services[i] = ServiceUsage{Name: svc.Name, Title: svc.Title}
		wg.Add(1)
		go func(u *ServiceUsage) {
			defer wg.Done()
			info, err := m.docker.Inspect(ctx, containerName(u.Name))
			if err != nil || !info.State.Running {
				return
			}
			u.Running = true
			if canStat {
				if x, err := st.Stats(ctx, containerName(u.Name)); err == nil {
					u.CPUPercent, u.MemBytes = x.CPUPercent, x.MemBytes
					mu.Lock()
					if x.MemLimit > out.MemTotal {
						out.MemTotal = x.MemLimit // unlimited containers report the host's memory
					}
					mu.Unlock()
				}
			}
		}(&out.Services[i])
	}
	wg.Wait()

	for i := range out.Services {
		if dir := m.serviceDir(out.Services[i].Name); dir != "" {
			out.Services[i].FileBytes = dirSize(dir)
		}
	}
	out.MediaBytes = dirSize(m.paths.local("synapse", "media_store"))

	if sizes, err := m.databaseSizes(ctx, s); err != nil {
		out.Note = "Couldn't read database sizes: " + err.Error()
	} else {
		for i := range out.Services {
			if db := serviceDatabase(out.Services[i].Name); db != "" {
				out.Services[i].DBBytes = sizes[db]
			}
		}
	}

	var fsst syscall.Statfs_t
	if syscall.Statfs(m.paths.Local, &fsst) == nil {
		out.DiskFree = fsst.Bavail * uint64(fsst.Bsize)
		out.DiskTotal = fsst.Blocks * uint64(fsst.Bsize)
	}
	return out
}

// serviceDir is the service's folder under the data directory.
func (m *Manager) serviceDir(svc string) string {
	if id, ok := bridgeID(svc); ok {
		return m.bridgeDir(id)
	}
	switch svc {
	case "synapse":
		return m.paths.local("synapse")
	case "postgres":
		return m.paths.local("postgres")
	case MASService:
		return m.masDir()
	case SygnalService:
		return m.sygnalDir()
	case LiveKitService:
		return m.callsDir()
	case SwarmService:
		return m.paths.local("swarm")
	case SearchService:
		return m.searchDir()
	}
	return ""
}

// serviceDatabase is the PostgreSQL database a service owns.
func serviceDatabase(svc string) string {
	if id, ok := bridgeID(svc); ok {
		return bridges.DatabaseName(id)
	}
	switch svc {
	case "synapse":
		return render.PostgresDatabase
	case MASService:
		return render.MASDatabase
	}
	return ""
}

func (m *Manager) databaseSizes(ctx context.Context, s settings.Settings) (map[string]int64, error) {
	rows, err := m.psqlQuery(ctx, s, "SELECT 'db|' || datname || '|' || pg_database_size(datname) FROM pg_database WHERE NOT datistemplate;")
	if err != nil {
		return nil, err
	}
	out := map[string]int64{}
	for _, r := range rows {
		f := strings.Split(r, "|")
		if len(f) == 3 && f[0] == "db" {
			n, _ := strconv.ParseInt(f[2], 10, 64)
			out[f[1]] = n
		}
	}
	return out, nil
}

// dirSize adds up the files under dir, counting hard links once per walk.
func dirSize(dir string) int64 {
	var total int64
	filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // unreadable parts are skipped, not fatal
		}
		if d.Type().IsRegular() {
			if info, err := d.Info(); err == nil {
				total += info.Size()
			}
		}
		return nil
	})
	return total
}
