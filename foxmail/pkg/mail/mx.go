package mail

import (
	"net"
)

func (m *Mail) MXHosts() ([]string, error) {
	mxRecords, err := net.LookupMX(m.ToDomain())
	if err != nil {
		return nil, err
	}
	hosts := make([]string, 0, len(mxRecords))
	for _, rec := range mxRecords {
		host := rec.Host
		if host[len(host)-1] != '.' {
			continue
		}
		hosts = append(hosts, host[:len(host)-1])
	}
	return hosts, nil
}
