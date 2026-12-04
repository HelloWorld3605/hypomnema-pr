package claude

import (
	"bytes"
	"encoding/json"
	"strconv"
)

// Small readers over a decoded Messages body. The builders work on maps; the
// ported predicates read the same shape CLIProxyAPI reads with ojson/gjson.

func at(root item, path ...string) any {
	var current any = root

	for _, key := range path {
		switch value := current.(type) {
		case item:
			next, ok := value[key]
			if !ok {
				return nil
			}

			current = next
		case []any:
			index, err := strconv.Atoi(key)
			if err != nil || index < 0 || index >= len(value) {
				return nil
			}

			current = value[index]
		default:
			return nil
		}
	}

	return current
}

func stringAt(root item, path ...string) string {
	value, _ := at(root, path...).(string)

	return value
}

func boolAt(root item, path ...string) bool {
	value, _ := at(root, path...).(bool)

	return value
}

func numberAt(root item, path ...string) (json.Number, bool) {
	value, ok := at(root, path...).(json.Number)

	return value, ok
}

func objectAt(root item, path ...string) item {
	value, _ := at(root, path...).(item)

	return value
}

func arrayAt(root item, path ...string) []any {
	value, _ := at(root, path...).([]any)

	return value
}

func existsAt(root item, path ...string) bool {
	var current any = root

	for _, key := range path {
		object, ok := current.(item)
		if !ok {
			return false
		}

		value, found := object[key]
		if !found {
			return false
		}

		current = value
	}

	return true
}

// normalizeBody decodes a body into the map shape the ported readers expect.
func normalizeBody(raw []byte) (item, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()

	var body item
	if err := decoder.Decode(&body); err != nil || body == nil {
		return nil, err
	}

	return body, nil
}
