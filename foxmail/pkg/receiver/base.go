package receiver

type Receiver interface {
	ListenAndServe() error
}
