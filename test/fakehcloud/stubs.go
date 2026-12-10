package fakehcloud

import (
	"github.com/cockroachdb/errors"
	"github.com/hetznercloud/hcloud-go/v2/hcloud/schema"
)

// AddPrimaryIP is a stub.
func (*Server) AddPrimaryIP(*schema.PrimaryIP) int64 { return 0 }

// PrimaryIP is a stub.
func (*Server) PrimaryIP(int64) (schema.PrimaryIP, bool) { return schema.PrimaryIP{}, false }

// AddCertificate is a stub.
func (*Server) AddCertificate(*schema.Certificate) int64 { return 0 }

// Certificate is a stub.
func (*Server) Certificate(int64) (schema.Certificate, bool) { return schema.Certificate{}, false }

// SetCertificateIssuance is a stub.
func (*Server) SetCertificateIssuance(int64, string) error { return errors.New("not implemented") }
