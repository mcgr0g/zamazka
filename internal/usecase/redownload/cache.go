package redownload

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strings"
	"sync"
	"time"

	"zamazka/internal/domain"
)

const defaultFilesCacheTTL = 10 * time.Minute

type torrentMetaKey struct {
	size        int64
	numFiles    int
	state       string
	contentPath string
	savePath    string
}

type cachedTorrentFiles struct {
	key      torrentMetaKey
	files    []domain.InputSnapshotFile
	cachedAt time.Time
}

type noMatchCacheKey struct {
	hash        string
	contentType domain.DownloadCategory
}

type cachedNoMatch struct {
	meta             torrentMetaKey
	candidatesDigest string
	cachedAt         time.Time
}

type evalCache struct {
	mu      sync.Mutex
	ttl     time.Duration
	files   map[string]cachedTorrentFiles
	noMatch map[noMatchCacheKey]cachedNoMatch
}

func newEvalCache(ttl time.Duration) *evalCache {
	if ttl <= 0 {
		ttl = defaultFilesCacheTTL
	}
	return &evalCache{
		ttl:     ttl,
		files:   make(map[string]cachedTorrentFiles),
		noMatch: make(map[noMatchCacheKey]cachedNoMatch),
	}
}

func buildTorrentMetaKey(dl *TorrentDownload) (torrentMetaKey, bool) {
	if dl == nil || dl.Size <= 0 {
		return torrentMetaKey{}, false
	}
	return torrentMetaKey{
		size:        dl.Size,
		numFiles:    dl.NumFiles,
		state:       strings.TrimSpace(dl.State),
		contentPath: strings.TrimSpace(dl.ContentPath),
		savePath:    strings.TrimSpace(dl.SavePath),
	}, true
}

func computeCandidatesDigest(candidates []domain.RedownloadHistoryCandidate) string {
	tokens := make([]string, 0, len(candidates))
	for i := range candidates {
		cand := &candidates[i]
		if len(cand.Snapshot.Files) == 0 {
			continue
		}
		token := strings.Join([]string{
			string(cand.Key.ContentType),
			strings.TrimSpace(cand.Key.ID),
			normalizeHash(cand.TorrentHash),
			string(cand.Revision),
			strings.TrimSpace(cand.Snapshot.FilesFingerprint),
			strings.TrimSpace(cand.Title),
		}, "|")
		tokens = append(tokens, token)
	}
	if len(tokens) == 0 {
		return ""
	}
	sort.Strings(tokens)
	sum := sha256.Sum256([]byte(strings.Join(tokens, "\n")))
	return hex.EncodeToString(sum[:])
}

func (c *evalCache) getFiles(normHash string, meta torrentMetaKey, now time.Time) ([]domain.InputSnapshotFile, bool) {
	if c == nil || normHash == "" {
		return nil, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.files[normHash]
	if !ok || entry.key != meta || now.Sub(entry.cachedAt) >= c.ttl {
		return nil, false
	}
	out := make([]domain.InputSnapshotFile, len(entry.files))
	copy(out, entry.files)
	return out, true
}

func (c *evalCache) putFiles(normHash string, meta torrentMetaKey, files []domain.InputSnapshotFile, now time.Time) {
	if c == nil || normHash == "" {
		return
	}
	cp := make([]domain.InputSnapshotFile, len(files))
	copy(cp, files)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.files[normHash] = cachedTorrentFiles{
		key:      meta,
		files:    cp,
		cachedAt: now,
	}
}

func (c *evalCache) isNoMatch(
	normHash string,
	contentType domain.DownloadCategory,
	meta torrentMetaKey,
	candidatesDigest string,
	now time.Time,
) bool {
	if c == nil || normHash == "" || candidatesDigest == "" {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.noMatch[noMatchCacheKey{hash: normHash, contentType: contentType}]
	if !ok || entry.meta != meta || entry.candidatesDigest != candidatesDigest || now.Sub(entry.cachedAt) >= c.ttl {
		return false
	}
	return true
}

func (c *evalCache) putNoMatch(
	normHash string,
	contentType domain.DownloadCategory,
	meta torrentMetaKey,
	candidatesDigest string,
	now time.Time,
) {
	if c == nil || normHash == "" || candidatesDigest == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.noMatch[noMatchCacheKey{hash: normHash, contentType: contentType}] = cachedNoMatch{
		meta:             meta,
		candidatesDigest: candidatesDigest,
		cachedAt:         now,
	}
}

func (c *evalCache) invalidateHash(normHash string) {
	if c == nil || normHash == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.files, normHash)
	for key := range c.noMatch {
		if key.hash == normHash {
			delete(c.noMatch, key)
		}
	}
}

func (c *evalCache) prune(activeByHash map[string]*TorrentDownload) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for hash := range c.files {
		if _, alive := activeByHash[hash]; !alive {
			delete(c.files, hash)
		}
	}
	for key := range c.noMatch {
		if _, alive := activeByHash[key.hash]; !alive {
			delete(c.noMatch, key)
		}
	}
}
