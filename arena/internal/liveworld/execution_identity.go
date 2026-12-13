package liveworld

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
)

const executionBundleHashDomain = "arena.execution.bundle.v1"

func executionBundleSHA256(
	baselineManifestBytes []byte,
	trafficManifestBytes []byte,
) string {
	hasher := sha256.New()

	writeExecutionHashFrame(
		hasher,
		[]byte(executionBundleHashDomain),
	)

	writeExecutionHashFrame(
		hasher,
		[]byte("baseline"),
	)

	writeExecutionHashFrame(
		hasher,
		baselineManifestBytes,
	)

	writeExecutionHashFrame(
		hasher,
		[]byte("traffic"),
	)

	writeExecutionHashFrame(
		hasher,
		trafficManifestBytes,
	)

	return hex.EncodeToString(
		hasher.Sum(nil),
	)
}

type executionHashWriter interface {
	Write([]byte) (int, error)
}

func writeExecutionHashFrame(
	writer executionHashWriter,
	raw []byte,
) {
	var length [8]byte

	binary.BigEndian.PutUint64(
		length[:],
		uint64(len(raw)),
	)

	_, _ = writer.Write(length[:])
	_, _ = writer.Write(raw)
}
