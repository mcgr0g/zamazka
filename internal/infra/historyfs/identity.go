package historyfs

import (
	"os"

	"zamazka/internal/domain"
)

// identityFromInfo извлекает признаки объекта файловой системы из os.FileInfo.
func identityFromInfo(info os.FileInfo) domain.FileIdentity {
	identity := domain.FileIdentity{
		Size:            info.Size(),
		ModTimeUnixNano: info.ModTime().UnixNano(),
	}
	fillNodeIdentity(&identity, info)
	return identity
}
