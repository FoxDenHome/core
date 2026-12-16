// Taken and modified from https://github.com/inconshreveable/go-vhost
package vhost

type Info interface {
	Host() string
	HeaderData() []byte
}
