//go:build !unix

package historyfs_test

import (
	"os"
	"testing"

	"zamazka/internal/domain"
)

func testIdentity(_ *testing.T, info os.FileInfo) domain.FileIdentity {
	return domain.FileIdentity{
		Size:            info.Size(),
		ModTimeUnixNano: info.ModTime().UnixNano(),
	}
}
