package gent

import (
	"strconv"
	"strings"
)

// The portable encoder already knows which fields belong to an application and which are
// transparent containers. Inspection uses that same traversal once. Keep an error at its leaf
// until map sorting is complete and the field has a stable path. Save and Clone have no
// inspection state and return the original error.
type inspectionErrors struct {
	total int
	keys  map[*byte]encodingValue
}

type inspectionError string

func (e inspectionError) Error() string { return string(e) }

func (e *inspectionErrors) count() int {
	if e == nil {
		return 0
	}
	return e.total
}

func (e *inspectionErrors) failed(binding registeredValue, err error) (encodingValue, error) {
	if e == nil {
		return encodingValue{}, err
	}
	if e.total == 0 {
		e.keys = make(map[*byte]encodingValue)
	}
	e.total++
	return encodingValue{Type: binding.id, Version: binding.version,
		Data: inspectionError(err.Error())}, nil
}

func displayChildPath(path, name string) string {
	return path + "/" + strings.ReplaceAll(strings.ReplaceAll(name, "~", "~0"), "/", "~1")
}

func displayPath(fields []string) string {
	var path string
	for _, field := range fields {
		path = displayChildPath(path, field)
	}
	return path
}

func (e *inspectionErrors) part(value encodingValue, path string) any {
	if err, failed := value.Data.(inspectionError); failed {
		return map[string]any{"unavailable": true, "path": path, "type": value.Type,
			"error": err.Error()}
	}
	value.Data = e.data(value.Data, path, value.Type)
	return value
}

// Only a partial tree needs this pass. Raw application JSON stays opaque, even when its
// properties look exactly like an envelope or an unavailable marker.
func (e *inspectionErrors) data(data any, path, kind string) any {
	switch value := data.(type) {
	case encodingValue:
		return e.part(value, path)
	case map[string]encodingValue:
		fields := make(map[string]any, len(value))
		for name, field := range value {
			fields[name] = e.part(field, displayChildPath(path, name))
		}
		return fields
	case encodedContainer[encodingValue]:
		return e.container(value, path, kind)
	case savedStreamChunk:
		chunk := make(map[string]any)
		if value.Content != nil {
			chunk["content"] = e.part(*value.Content, path+"/content")
		}
		if value.SourceMessageIds != nil {
			chunk["sourceMessageIds"] = value.SourceMessageIds
		}
		return chunk
	default:
		return data
	}
}

func (e *inspectionErrors) container(c encodedContainer[encodingValue], path, kind string) any {
	fields := map[string]any{"element": c.Element}
	if c.Nil {
		fields["nil"] = true
	}
	if c.Key != "" {
		fields["key"] = c.Key
	}
	if len(c.Values) > 0 {
		values := make([]any, len(c.Values))
		for i, value := range c.Values {
			child := path
			if kind != "pointer" {
				child += "/" + strconv.Itoa(i)
			}
			values[i] = e.part(value, child)
		}
		fields["values"] = values
	}
	if len(c.Items) > 0 {
		items := make([]map[string]any, len(c.Items))
		for i, item := range c.Items {
			entry := path + "/items/" + strconv.Itoa(i)
			var key any = item.Key
			if tree, ok := e.keys[&item.Key.Data[0]]; ok {
				key = e.part(tree, entry+"/key")
			}
			items[i] = map[string]any{"key": key, "value": e.part(item.Value, entry+"/value")}
		}
		fields["items"] = items
	}
	return fields
}
