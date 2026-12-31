package daemon

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/YourDoritos/pvpn/internal/config"
)

// TestConfigAccessRace drives the config accessors concurrently to guard #6:
// Config.Reload does a whole-struct overwrite, which raced the daemon's many
// d.cfg reads. Readers go through cfgSnapshot (RLock + value copy); writers
// through withConfig (Lock), including one doing the full *c = *fresh overwrite
// Reload performs. Run with -race.
func TestConfigAccessRace(t *testing.T) {
	d := &Daemon{cfg: &config.Config{}}

	var wg sync.WaitGroup
	stop := make(chan struct{})

	// Writer 0: full-struct overwrite, exactly like Config.Reload.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			d.withConfig(func(c *config.Config) {
				*c = config.Config{}
				c.Server.LastServer = "reloaded"
				c.Server.History = []string{"a", "b", "c"}
				c.Profiles = []config.ProfileConfig{{Name: "p"}}
			})
		}
	}()

	// Writers 1..3: in-place field mutation via the config mutators.
	for i := 1; i < 4; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			name := fmt.Sprintf("server-%d", n)
			for {
				select {
				case <-stop:
					return
				default:
				}
				d.withConfig(func(c *config.Config) {
					c.Server.LastServer = name
					c.AddHistory(name)
				})
			}
		}(i)
	}

	// Readers: snapshot, then read scalars and range the slice fields after
	// releasing the lock (the safety the snapshot design relies on).
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				cfg := d.cfgSnapshot()
				_ = cfg.Connection.AutoConnect
				_ = cfg.Server.LastServer
				for _, h := range cfg.Server.History {
					_ = h
				}
				for _, p := range cfg.Profiles {
					_ = p.Name
				}
			}
		}()
	}

	time.Sleep(50 * time.Millisecond)
	close(stop)
	wg.Wait()
}
