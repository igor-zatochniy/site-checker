package sitechecker

import (
	"context"
	"net"
	"sync/atomic"
	"time"
)

const connectionProbeTimeout = 4 * time.Second

// connectionProbeTargets are large services that practically never go down
// together. Two of them need no DNS, one is what Windows itself asks.
var connectionProbeTargets = []string{"1.1.1.1:443", "8.8.8.8:443", "www.msftconnecttest.com:80"}

// InternetConnection tells a site that is down from a computer that is offline.
// A server is always online, but a laptop loses its network all the time, and
// then every site would look down at once.
type InternetConnection struct {
	targets []string
	dial    func(ctx context.Context, network, address string) (net.Conn, error)
	offline atomic.Bool
}

func NewInternetConnection() *InternetConnection {
	return &InternetConnection{targets: connectionProbeTargets, dial: (&net.Dialer{}).DialContext}
}

func (c *InternetConnection) Offline() bool {
	return c.offline.Load()
}

// caused reports whether a check failed because of this computer. An answer of
// any kind proves that the connection works.
func (c *InternetConnection) caused(ctx context.Context, result CheckResult) bool {
	if c == nil {
		return false
	}
	if result.StatusCode != 0 {
		c.offline.Store(false)
		return false
	}
	offline := !c.reachesAny(ctx)
	if ctx.Err() != nil {
		return false
	}
	c.offline.Store(offline)
	return offline
}

func (c *InternetConnection) reachesAny(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, connectionProbeTimeout)
	defer cancel()
	reached := make(chan bool, len(c.targets))
	for _, target := range c.targets {
		go func() {
			connection, err := c.dial(ctx, "tcp", target)
			if err == nil {
				_ = connection.Close()
			}
			reached <- err == nil
		}()
	}
	for range c.targets {
		if <-reached {
			return true
		}
	}
	return false
}
