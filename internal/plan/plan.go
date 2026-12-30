// Package plan compiles a benchmark case into the exact list of calls that a driver makes.
//
// A plan holds every key, every value, every call, and the expected results.
// A driver replays it and makes no decision about the workload, so all languages do the same work.
// docs/driver-protocol.md defines the file format.
package plan

import (
	"bytes"
	"encoding/binary"
	"math"
)

// Magic is the first eight bytes of a plan file. The last byte is the format version.
const Magic = "KVBPLAN\x01"

// NoValue is the value length of an item that has no value.
const NoValue = math.MaxUint32

// StepKind identifies the work of one step.
type StepKind uint32

const (
	StepOpen StepKind = iota + 1
	StepClose
	StepRun
	StepVerify
	StepSnapshot
	StepCrash
)

// OpKind identifies one database call.
type OpKind uint32

const (
	OpGet OpKind = iota + 1
	OpPut
	OpDelete
	OpGetBatch
	OpPutBatch
	OpDeleteBatch
	OpTransaction
	OpScanPrefix
	OpScanRange
	OpSync
	OpCollectionCreate
	OpCollectionPutBatch
	OpCollectionGet
	OpBucketCreate
	OpBucketDelete
	OpBucketExists
)

var opNames = map[OpKind]string{
	OpGet: "get", OpPut: "put", OpDelete: "delete",
	OpGetBatch: "get-batch", OpPutBatch: "put-batch", OpDeleteBatch: "delete-batch",
	OpTransaction: "transaction", OpScanPrefix: "scan-prefix", OpScanRange: "scan-range", OpSync: "sync",
	OpCollectionCreate: "collection-create", OpCollectionPutBatch: "collection-put-batch", OpCollectionGet: "collection-get",
	OpBucketCreate: "bucket-create", OpBucketDelete: "bucket-delete", OpBucketExists: "bucket-exists",
}

// String returns the name that drivers use to say which operations an engine supports.
func (kind OpKind) String() string { return opNames[kind] }

// OpNames returns the names of all operations in the order of the protocol.
func OpNames() []string {
	var names []string
	for kind := OpGet; kind <= OpBucketExists; kind++ {
		names = append(names, kind.String())
	}
	return names
}

// Mode is the durability mode of an open step.
type Mode uint32

const (
	ModeDurable Mode = iota + 1
	ModeNoCommitSync
)

// Flags of a step.
const (
	StepTimed    uint32 = 1 << iota // Measure the elapsed time of the step.
	StepLatency                     // Measure each call too.
	StepChecksum                    // Checksum is valid. It is not valid when reads and writes run at the same time.
)

// OpReverse makes a range scan go from the last key to the first key.
const OpReverse uint32 = 1

// Step is one part of a plan. First and Count select ops for a run step, and items for a verify step.
type Step struct {
	Kind     StepKind
	Mode     Mode
	Clients  uint32
	Flags    uint32
	First    uint32
	Count    uint32
	Entries  uint64
	Checksum uint64
}

// Op is one database call. Its items are the path of a collection, then the keys to read, then the entries to write.
type Op struct {
	Kind       OpKind
	FirstItem  uint32
	PathItems  uint32
	ReadItems  uint32
	WriteItems uint32
	Limit      uint32
	Flags      uint32
	Reserved   uint32
}

// Item is one key with an optional value. Offsets start at the beginning of the blob.
type Item struct {
	KeyOffset   uint64
	ValueOffset uint64
	KeyLength   uint32
	ValueLength uint32
}

// StepInfo holds the facts of a step that only the runner and the report need.
type StepInfo struct {
	Timer string // Name of the timer, or empty for a step without a time.
	Label string
	Calls int // Calls that count as operations. A sync or read that follows each call is a part of that call.
	Keys  int // Keys that the calls read, write, or delete.
}

// Plan is the work of one driver process.
type Plan struct {
	Steps []Step
	Ops   []Op
	Items []Item
	Blob  []byte

	Info    []StepInfo
	Crashes bool // The process kills itself at the end of this plan.
}

// Encode returns the file format of the plan.
func (p *Plan) Encode() ([]byte, error) {
	var buffer bytes.Buffer
	const headerBytes = 8 + 8*8
	stepsOffset := uint64(headerBytes)
	opsOffset := stepsOffset + uint64(binary.Size(p.Steps))
	itemsOffset := opsOffset + uint64(binary.Size(p.Ops))
	blobOffset := itemsOffset + uint64(binary.Size(p.Items))
	buffer.Grow(int(blobOffset) + len(p.Blob))
	buffer.WriteString(Magic)
	for _, part := range []any{
		[]uint64{
			stepsOffset, uint64(len(p.Steps)),
			opsOffset, uint64(len(p.Ops)),
			itemsOffset, uint64(len(p.Items)),
			blobOffset, uint64(len(p.Blob)),
		},
		p.Steps, p.Ops, p.Items, p.Blob,
	} {
		if err := binary.Write(&buffer, binary.LittleEndian, part); err != nil {
			return nil, err
		}
	}
	return buffer.Bytes(), nil
}

// Operations returns the operations that the plan needs from an engine, and the size of its longest key.
func (p *Plan) Operations() (map[OpKind]bool, int) {
	operations := make(map[OpKind]bool)
	for _, op := range p.Ops {
		operations[op.Kind] = true
	}
	longest := uint32(0)
	for _, item := range p.Items {
		longest = max(longest, item.KeyLength)
	}
	return operations, int(longest)
}
