package conn

import (
	"net"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

type Listener interface {
	Start()
	IPProto() string
	Addr() net.Addr
	Close() error
}

var RawConnectionsTotal = promauto.NewCounterVec(
	prometheus.CounterOpts{
		Name: "foxingress_raw_connections_total",
		Help: "Total number of connections accepted by a listener",
	},
	[]string{"proto", "ipproto", "listener"},
)

var OpenConnections = promauto.NewGaugeVec(
	prometheus.GaugeOpts{
		Name: "foxingress_open_connections",
		Help: "Number of open connections",
	},
	[]string{"proto", "ipproto", "listener", "host", "backend"},
)

var ConnectionsTotal = promauto.NewCounterVec(
	prometheus.CounterOpts{
		Name: "foxingress_connections_total",
		Help: "Total number of connections",
	},
	[]string{"proto", "ipproto", "listener", "host", "backend"},
)

var ConnectionErrorsTotal = promauto.NewCounterVec(
	prometheus.CounterOpts{
		Name: "foxingress_connection_errors_total",
		Help: "Total number of connection errors",
	},
	[]string{"proto", "ipproto", "listener", "host", "backend"},
)
