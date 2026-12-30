package agent

import (
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// At AWS the disk of a new VM is filled from the image only when a part of it is read for the first time. One reader after the other gets a few MB
// a second, many at once get as much as the disk can do. So these files are read before the start of the VM and of its first job wait for them.

// step is a group of files that are read at the same time. A step begins when the one before is done.
type step struct {
	name    string
	paths   []string // patterns of filepath.Glob; a directory stands for everything in it
	readers int
	skip    string // files whose name begins like this are left to a later step
}

// jobFiles are the files of the job image, one directory for each of its layers.
const jobFiles = "/var/lib/containerd/io.containerd.snapshotter.v1.overlayfs/snapshots/*/fs"

// What is needed first comes first. A file that is missing in a list is only read later, or when somebody needs it.
var steps = []step{
	{"programs of the VM", []string{
		"/usr/bin/sysbox-*", "/usr/bin/containerd*", "/usr/bin/docker*", "/usr/bin/runc", "/usr/local/bin/runner-fleet-agent",
		"/usr/sbin/xtables-nft-multi", "/usr/lib/x86_64-linux-gnu/xtables",
		"/var/lib/containerd/*/*.db", "/var/lib/docker/*/*.db", "/var/lib/docker/*/*/*.db",
	}, 64, ""},
	{"start of a job", []string{
		jobFiles + "/usr/bin/docker*", jobFiles + "/usr/bin/containerd*", jobFiles + "/usr/bin/runc", jobFiles + "/usr/bin/bash", jobFiles + "/usr/bin/setpriv",
		jobFiles + "/usr/sbin/xtables-nft-multi", jobFiles + "/usr/lib/x86_64-linux-gnu/lib[a-z]*.so*", jobFiles + "/home/runner/*.sh", jobFiles + "/home/runner/bin",
	}, 64, "libLLVM"}, // large, and only for browsers
	{"first steps of a job", []string{jobFiles + "/home/runner/externals/node[0-9][0-9]/bin", jobFiles + "/usr/bin/git", jobFiles + "/usr/lib/git-core", jobFiles + "/usr/local/bin"}, 64, ""},
	// Beside a job that runs already, so with fewer readers.
	{"rest of the job image", []string{jobFiles}, 16, ""},
}

// ReadAhead reads the files of a VM that its start and its first jobs need. It changes nothing, and a file that cannot be read is left out.
func ReadAhead(log *slog.Logger) { readAhead("", steps, log) }

func readAhead(root string, steps []step, log *slog.Logger) {
	const part = 1 << 20
	type piece struct {
		path string
		at   int64
	}
	seen := map[string]bool{}
	for _, s := range steps {
		began := time.Now()
		pieces := make(chan piece, 1024)
		var bytes atomic.Int64
		var wg sync.WaitGroup
		for range s.readers {
			wg.Go(func() {
				buffer := make([]byte, part)
				for p := range pieces {
					f, err := os.Open(p.path)
					if err != nil {
						continue
					}
					n, _ := f.ReadAt(buffer, p.at)
					_ = f.Close()
					bytes.Add(int64(n))
				}
			})
		}
		files := 0
		for _, pattern := range s.paths {
			found, _ := filepath.Glob(root + pattern) // the only error is a bad pattern, and a test looks for that
			for _, top := range found {
				_ = filepath.WalkDir(top, func(path string, entry fs.DirEntry, err error) error {
					if err != nil || !entry.Type().IsRegular() || seen[path] || s.skip != "" && strings.HasPrefix(entry.Name(), s.skip) {
						return nil // the next file may be there
					}
					info, err := entry.Info()
					if err != nil {
						return nil // the same
					}
					seen[path] = true
					files++
					for at := int64(0); at < info.Size(); at += part {
						pieces <- piece{path, at}
					}
					return nil
				})
			}
		}
		close(pieces)
		wg.Wait()
		log.Info("read ahead", "what", s.name, "files", files, "mb", bytes.Load()>>20, "seconds", time.Since(began).Seconds())
	}
}
