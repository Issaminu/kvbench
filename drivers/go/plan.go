package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"unsafe"
)

// This file reads the plan format of docs/driver-protocol.md.

const planMagic = "KVBPLAN\x01"

const noValue = 1<<32 - 1

const (
	stepOpen = iota + 1
	stepClose
	stepRun
	stepVerify
	stepSnapshot
	stepCrash
)

const (
	stepTimed = 1 << iota
	stepLatency
	stepChecksum
)

const (
	opGet = iota + 1
	opPut
	opDelete
	opGetBatch
	opPutBatch
	opDeleteBatch
	opTransaction
	opScanPrefix
	opScanRange
	opSync
	opCollectionCreate
	opCollectionPutBatch
	opCollectionGet
	opBucketCreate
	opBucketDelete
	opBucketExists
)

const opReverse = 1

type step struct {
	kind, mode, clients, flags, first, count uint32
	entries, checksum                        uint64
}

type op struct {
	kind, firstItem, pathItems, readItems, writeItems, limit, flags, _ uint32
}

type item struct {
	keyOffset, valueOffset uint64
	keyLength, valueLength uint32
}

type plan struct {
	steps []step
	ops   []op
	items []item
	blob  []byte
}

func readPlan(path string) (*plan, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(data) < 72 || string(data[:8]) != planMagic {
		return nil, errors.New("the file is not a plan of this version")
	}
	if binary.NativeEndian.Uint16([]byte{1, 0}) != 1 {
		return nil, errors.New("plans need a little-endian processor")
	}
	p := &plan{}
	if p.steps, err = section[step](data, 0); err != nil {
		return nil, err
	}
	if p.ops, err = section[op](data, 1); err != nil {
		return nil, err
	}
	if p.items, err = section[item](data, 2); err != nil {
		return nil, err
	}
	p.blob, err = section[byte](data, 3)
	return p, err
}

// section returns one table of the file without a copy.
func section[T any](data []byte, number int) ([]T, error) {
	offset := binary.LittleEndian.Uint64(data[8+number*16:])
	count := binary.LittleEndian.Uint64(data[16+number*16:])
	var zero T
	size := uint64(unsafe.Sizeof(zero))
	if offset > uint64(len(data)) || count > (uint64(len(data))-offset)/size {
		return nil, fmt.Errorf("plan section %d is outside the file", number)
	}
	if count == 0 {
		return nil, nil
	}
	first := unsafe.Pointer(&data[offset])
	if uintptr(first)%unsafe.Alignof(zero) != 0 {
		return nil, fmt.Errorf("plan section %d is not aligned", number)
	}
	return unsafe.Slice((*T)(first), count), nil
}

func (p *plan) key(index uint32) []byte {
	item := &p.items[index]
	end := item.keyOffset + uint64(item.keyLength)
	return p.blob[item.keyOffset:end:end]
}

func (p *plan) value(index uint32) []byte {
	item := &p.items[index]
	if item.valueLength == noValue {
		return nil
	}
	end := item.valueOffset + uint64(item.valueLength)
	return p.blob[item.valueOffset:end:end]
}
