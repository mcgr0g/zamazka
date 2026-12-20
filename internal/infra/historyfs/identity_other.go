//go:build !unix

package historyfs

import (
	"os"

	"zamazka/internal/domain"
)

func fillNodeIdentity(_ *domain.FileIdentity, _ os.FileInfo) {}
