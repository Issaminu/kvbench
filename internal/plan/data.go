package plan

import (
	"encoding/binary"
	"fmt"
)

// This file makes the keys, values, and orders. The same case always gives the same bytes.

const missingSpace = 1 << 32 // A key space that no case writes.

// newValue returns a value with other bytes than the values before it.
func (comp *compiler) newValue(length int) value {
	comp.valueNumber++
	return value{offset: comp.valueNumber * 4_099 % uint64(len(comp.pool)-length), length: uint32(length)}
}

// makeKey returns the key of one record.
func (comp *compiler) makeKey(space, index int) string {
	if comp.c.Keys.Format == "text" {
		if space == 1 {
			return fmt.Sprintf("item/%08d", index)
		}
		return fmt.Sprintf("item-%d/%08d", space, index)
	}
	key := make([]byte, max(16, comp.c.Keys.Size))
	binary.BigEndian.PutUint64(key, uint64(space))
	binary.BigEndian.PutUint64(key[len(key)-8:], uint64(index))
	return string(key)
}

// missingKey returns a key that no case writes. Its position is relative to the loaded records.
func (comp *compiler) missingKey(position string, index int) (string, error) {
	switch position {
	case "below":
		return comp.makeKey(0, index), nil
	case "between":
		return comp.makeKey(1, index) + "\x00", nil
	case "above":
		return comp.makeKey(missingSpace, index), nil
	case "any":
		return comp.missingKey([]string{"below", "between", "above"}[index%3], index)
	default:
		return "", fmt.Errorf("unknown position of missing keys %q", position)
	}
}

// mix is the SplitMix64 output function. It gives the same sequence on every platform and Go version.
func mix(number uint64) uint64 {
	number += 0x9e3779b97f4a7c15
	number = (number ^ number>>30) * 0xbf58476d1ce4e5b9
	number = (number ^ number>>27) * 0x94d049bb133111eb
	return number ^ number>>31
}

// permutation returns the numbers from 0 to count-1 in a fixed pseudo-random order.
func (comp *compiler) permutation(count, seed int) []int {
	id := [2]int{count, seed}
	if known, ok := comp.permutations[id]; ok {
		return known
	}
	order := make([]int, count)
	for i := range order {
		order[i] = i
	}
	for i := count - 1; i > 0; i-- {
		j := int(mix(uint64(seed)<<32+uint64(i)) % uint64(i+1))
		order[i], order[j] = order[j], order[i]
	}
	comp.permutations[id] = order
	return order
}

func randomBytes(count int) []byte {
	data := make([]byte, count)
	for i := range data {
		data[i] = byte(mix(uint64(i/8)) >> (i % 8 * 8))
	}
	return data
}
