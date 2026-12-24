//go:build !unix

package animeprocessing

import (
	"os"

	"zamazka/internal/domain"
)

func fileIdentityFromInfo(info os.FileInfo) domain.FileIdentity {
	return domain.FileIdentity{
		Size:            info.Size(),
		ModTimeUnixNano: info.ModTime().UnixNano(),
	}
}
