//go:build !darwin

package xpc

import "context"

// Dictionary is an owned reference to an XPC dictionary.
type Dictionary struct{}

// NewDictionary returns ErrUnsupported.
func NewDictionary() (*Dictionary, error) { return nil, ErrUnsupported }

func (d *Dictionary) Close()                                 {}
func (d *Dictionary) SetString(key, value string) error      { return ErrUnsupported }
func (d *Dictionary) SetData(key string, value []byte) error { return ErrUnsupported }
func (d *Dictionary) SetBool(key string, value bool) error   { return ErrUnsupported }
func (d *Dictionary) SetInt64(key string, value int64) error { return ErrUnsupported }
func (d *Dictionary) SetUint64(key string, v uint64) error   { return ErrUnsupported }
func (d *Dictionary) String(key string) (string, bool)       { return "", false }
func (d *Dictionary) Data(key string) ([]byte, bool)         { return nil, false }
func (d *Dictionary) Bool(key string) bool                   { return false }
func (d *Dictionary) Int64(key string) int64                 { return 0 }
func (d *Dictionary) Uint64(key string) uint64               { return 0 }

// Conn is a connection to an XPC Mach service.
type Conn struct{}

// Dial returns ErrUnsupported.
func Dial(service string) (*Conn, error) { return nil, ErrUnsupported }

func (c *Conn) Close() error { return nil }

func (c *Conn) Send(ctx context.Context, msg *Dictionary) (*Dictionary, error) {
	return nil, ErrUnsupported
}
