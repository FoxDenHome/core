package metrics

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

var ConnectionsTotal = promauto.NewCounterVec(
	prometheus.CounterOpts{
		Name: "foxmail_connections_total",
		Help: "Total number of connections",
	},
	[]string{"proto"},
)
