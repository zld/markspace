package offscreen

import "crypto/md5"

func md5sum(b []byte) []byte {
	sum := md5.Sum(b)
	return sum[:]
}
