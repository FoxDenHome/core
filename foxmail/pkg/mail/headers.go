package mail

import (
	"fmt"
)

func (m *Mail) AddHeader(name, value string) {
	m.data = append([]byte(fmt.Sprintf("%s: %s\r\n", name, value)), m.data...)
}
