package s3

import (
	"context"
	"strings"

	"github.com/ridoysheikh/syncloud/internal/s3conn"
)

// Repoint changes a connection's address and keys without trying them: a
// recovery has just read the storage with them. An empty region keeps the
// stored one.
func (m *Manager) Repoint(ctx context.Context, ref string, in EndpointInput) error {
	e, err := m.st.S3EndpointByRef(ctx, ref)
	if err != nil {
		return err
	}
	u, err := s3conn.ParseURL(in.URL)
	if err != nil {
		return ErrInvalid{err}
	}
	e.URL, e.AccessKeyID, e.PathStyle = u, strings.TrimSpace(in.AccessKeyID), e.PathStyle || in.PathStyle
	if r := strings.TrimSpace(in.Region); r != "" {
		e.Region = r
	}
	e.SecretEnc = m.box.Seal([]byte(in.SecretAccessKey), aad(e.ID))
	return m.st.PutS3Endpoint(ctx, e)
}
