package emberdb

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// Every key in the database starts with a byte that says what it holds: 'c'
// for the schema of a table, 'r' for a row.
const (
	prefixCatalog = 'c'
	prefixRow     = 'r'
)

// tablePrefix starts every row key of a table: 'r' and the table id in
// big-endian order, so that the rows of one table sit together in the tree.
func tablePrefix(id uint32) []byte {
	b := make([]byte, 5)
	b[0] = prefixRow
	binary.BigEndian.PutUint32(b[1:], id)
	return b
}

// rowKey is the key of the row whose primary key is pk, an int64 or a
// string. The encoding keeps the order of the values: comparing two keys as
// bytes gives the same answer as comparing their values.
func rowKey(id uint32, pk interface{}) []byte {
	k := tablePrefix(id)
	switch v := pk.(type) {
	case int64:
		// Flipping the sign bit moves negative numbers below positive ones,
		// and big-endian puts the most significant byte first.
		return binary.BigEndian.AppendUint64(k, uint64(v)^(1<<63))
	case string:
		// A text key is the last part of the key, so its bytes can go in as
		// they are.
		return append(k, v...)
	}
	panic(fmt.Sprintf("emberdb: primary key of type %T", pk))
}

// Tags of the values in an encoded row.
const (
	tagNull = 0
	tagInt  = 1
	tagText = 2
)

var errBadRow = errors.New("emberdb: damaged row")

// encodeRow encodes the values of a row: their number, then for each value a
// tag byte followed by a varint for an integer, or a length and the bytes for
// text.
func encodeRow(vals []interface{}) []byte {
	b := binary.AppendUvarint(nil, uint64(len(vals)))
	for _, v := range vals {
		switch v := v.(type) {
		case nil:
			b = append(b, tagNull)
		case int64:
			b = append(b, tagInt)
			b = binary.AppendVarint(b, v)
		case string:
			b = append(b, tagText)
			b = binary.AppendUvarint(b, uint64(len(v)))
			b = append(b, v...)
		default:
			panic(fmt.Sprintf("emberdb: value of type %T", v))
		}
	}
	return b
}

// decodeRow reverses encodeRow. Damaged input gives an error, never a panic.
func decodeRow(b []byte) ([]interface{}, error) {
	n, k := binary.Uvarint(b)
	if k <= 0 || n > uint64(len(b)) { // every value takes at least a byte
		return nil, errBadRow
	}
	b = b[k:]
	vals := make([]interface{}, 0, n)
	for i := uint64(0); i < n; i++ {
		if len(b) == 0 {
			return nil, errBadRow
		}
		tag := b[0]
		b = b[1:]
		switch tag {
		case tagNull:
			vals = append(vals, nil)
		case tagInt:
			v, k := binary.Varint(b)
			if k <= 0 {
				return nil, errBadRow
			}
			vals = append(vals, v)
			b = b[k:]
		case tagText:
			l, k := binary.Uvarint(b)
			if k <= 0 || l > uint64(len(b)-k) {
				return nil, errBadRow
			}
			b = b[k:]
			vals = append(vals, string(b[:l]))
			b = b[l:]
		default:
			return nil, errBadRow
		}
	}
	if len(b) != 0 {
		return nil, errBadRow
	}
	return vals, nil
}
