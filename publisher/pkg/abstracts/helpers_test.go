package abstracts

import (
	"bytes"
	"compress/gzip"
)

// compressForTest gzips raw JSON so the decode tests can exercise
// decodeIndex without touching R2 or the gzip helpers in other packages.
func compressForTest(raw []byte) ([]byte, error) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	if _, err := gz.Write(raw); err != nil {
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
