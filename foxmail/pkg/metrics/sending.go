package metrics

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

var SendErrorsTotal = promauto.NewCounterVec(
	prometheus.CounterOpts{
		Name: "foxmail_send_errors_total",
		Help: "Total number of E-Mail sending errors",
	},
	[]string{"from", "mx"},
)

var DeliveredTotal = promauto.NewCounterVec(
	prometheus.CounterOpts{
		Name: "foxmail_delivered_total",
		Help: "Total number of delivered E-Mails",
	},
	[]string{"from"},
)

var RejectedTotal = promauto.NewCounterVec(
	prometheus.CounterOpts{
		Name: "foxmail_rejected_total",
		Help: "Total number of rejected E-Mails",
	},
	[]string{"from"},
)
