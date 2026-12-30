package receipt

import "fmt"

func find(input any, id uint64, path string) (any, error) {
	m, err := asMap(input, path)
	if err != nil {
		return nil, err
	}
	var found any
	seen := false
	for _, entry := range m {
		key, ok := entry.Key.(uint64)
		if !ok || key > 255 {
			return nil, invalid(path+" member key", "an unsigned byte field ID", entry.Key)
		}
		if key == id {
			if seen {
				return nil, fmt.Errorf("receipt: duplicate %s member %d", path, id)
			}
			seen, found = true, entry.Value
		}
	}
	if !seen {
		return nil, fmt.Errorf("receipt: missing %s member %d", path, id)
	}
	return found, nil
}

func dictionaryReceipt(input any) error {
	m, err := asMap(input, "DictionaryReceipt")
	if err != nil {
		return err
	}
	if len(m) != 4 {
		return fmt.Errorf("receipt: DictionaryReceipt requires four members")
	}
	kind, err := find(input, 0, "DictionaryReceipt")
	if err != nil {
		return err
	}
	tag, ok := kind.(uint64)
	if !ok {
		return invalid("DictionaryReceipt.kind", "an unsigned integer", kind)
	}
	switch tag {
	case 60:
		return dictionaryDump(input)
	case 61:
		return dictionaryTouch(input)
	default:
		return fmt.Errorf("receipt: invalid DictionaryReceipt kind %d", tag)
	}
}

func dictionaryDump(input any) error {
	m, err := asMap(input, "DictionaryDumpReceipt")
	if err != nil {
		return err
	}
	if len(m) != 4 {
		return fmt.Errorf("receipt: DictionaryDumpReceipt requires four members")
	}
	for id := uint64(0); id < 4; id++ {
		if _, err := find(input, id, "DictionaryDumpReceipt"); err != nil {
			return err
		}
	}
	inc, _ := find(input, 1, "DictionaryDumpReceipt")
	if err := check(inc, bin16, "DictionaryDumpReceipt.incarnation", nil, 0); err != nil {
		return err
	}
	watermark, _ := find(input, 2, "DictionaryDumpReceipt")
	if err := unsigned(watermark, 64, "DictionaryDumpReceipt.watermark"); err != nil {
		return err
	}
	entries, _ := find(input, 3, "DictionaryDumpReceipt")
	items, err := asArray(entries, "DictionaryDumpReceipt.entries")
	if err != nil {
		return err
	}
	var previous uint64
	for i, item := range items {
		pair, ok := item.([]any)
		if !ok || len(pair) != 2 {
			return invalid(fmt.Sprintf("DictionaryDumpReceipt.entries[%d]", i), "a two-item array", item)
		}
		id, ok := pair[0].(uint64)
		if !ok || id == 0 {
			return invalid("DictionaryDumpReceipt.entry id", "a nonzero unsigned integer", pair[0])
		}
		if i > 0 && id <= previous {
			return fmt.Errorf("receipt: DictionaryDumpReceipt IDs must be strictly ascending")
		}
		previous = id
		if _, ok := pair[1].(string); !ok {
			return invalid("DictionaryDumpReceipt.entry name", "a string", pair[1])
		}
	}
	return nil
}

func dictionaryTouch(input any) error {
	m, err := asMap(input, "DictionaryTouchReceipt")
	if err != nil {
		return err
	}
	if len(m) != 4 {
		return fmt.Errorf("receipt: DictionaryTouchReceipt requires four members")
	}
	for id := uint64(0); id < 4; id++ {
		if _, err := find(input, id, "DictionaryTouchReceipt"); err != nil {
			return err
		}
	}
	inc, _ := find(input, 1, "DictionaryTouchReceipt")
	if err := check(inc, bin16, "DictionaryTouchReceipt.incarnation", nil, 0); err != nil {
		return err
	}
	high, _ := find(input, 2, "DictionaryTouchReceipt")
	if err := unsigned(high, 64, "DictionaryTouchReceipt.observed_high"); err != nil {
		return err
	}
	ids, _ := find(input, 3, "DictionaryTouchReceipt")
	items, err := asArray(ids, "DictionaryTouchReceipt.ids")
	if err != nil {
		return err
	}
	for i, item := range items {
		if err := unsigned(item, 64, fmt.Sprintf("DictionaryTouchReceipt.ids[%d]", i)); err != nil {
			return err
		}
		if item == uint64(0) {
			return fmt.Errorf("receipt: dictionary touch IDs must be nonzero")
		}
	}
	return nil
}
