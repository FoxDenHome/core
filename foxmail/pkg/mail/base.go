package mail

import (
	"crypto/rand"

	"github.com/FoxDenHome/core/foxmail/pkg/util"
	"github.com/google/uuid"
)

type Mail struct {
	id   uuid.UUID
	from string
	to   string
	data []byte
}

func New(from string, to string, data []byte) *Mail {
	mailId, err := uuid.NewRandomFromReader(rand.Reader)
	if err != nil {
		panic(err)
	}
	mail := &Mail{
		id:   mailId,
		from: from,
		to:   to,
		data: data,
	}
	mail.AddHeader("foxMail-ID", mailId.String())

	return mail
}

func (m *Mail) From() string {
	return m.from
}

func (m *Mail) To() string {
	return m.to
}

func (m *Mail) ID() uuid.UUID {
	return m.id
}

func (m *Mail) Data() []byte {
	return m.data
}

func (m *Mail) ToDomain() string {
	return util.MailToDomain(m.to)
}
