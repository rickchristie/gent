package gent

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// NativeFileItem keeps the exact bytes before, between, and after embedded base64 files. A
// noncanonical JSON escape can have several equivalent spellings. In that case Exact holds
// the original item so an audit or a continuation can recover the actual provider response.
type NativeFileItem struct {
	Fragments [][]byte
	Files     []*AttachmentRef
	Exact     *AttachmentRef
}

// ReadItems returns the exact ordered native items for this response. Only referenced files
// in this response are opened. Treat the returned items as read-only.
func (native *ProviderContinuation) ReadItems(
	ctx context.Context, store AttachmentStore,
) ([]json.RawMessage, error) {
	p := &attachmentPass{ctx: ctx, store: store, expand: true}
	return p.nativeItems(native)
}

func (p *attachmentPass) nativeItems(native *ProviderContinuation) ([]json.RawMessage, error) {
	if len(native.FileItems) == 0 {
		return native.Items, nil
	}
	items := slices.Clone(native.Items)
	for index, item := range native.FileItems {
		if index < 0 || index >= len(items) || items[index] != nil || item == nil {
			return nil, fmt.Errorf("gent: invalid native attachment item %d", index)
		}
		data, err := p.expandNativeItem(item)
		if err != nil {
			return nil, fmt.Errorf("gent: read %s native item %d: %w", native.Provider, index, err)
		}
		if !json.Valid(data) {
			return nil, fmt.Errorf("gent: invalid reconstructed %s native item %d", native.Provider, index)
		}
		items[index] = data
	}
	return items, nil
}

func (item *NativeFileItem) references() ([]*AttachmentRef, error) {
	if item.Exact != nil && len(item.Files) == 0 && len(item.Fragments) == 0 {
		return []*AttachmentRef{item.Exact}, nil
	}
	if item.Exact != nil || len(item.Files) == 0 || len(item.Fragments)-1 != len(item.Files) {
		return nil, fmt.Errorf("gent: invalid native file fragments")
	}
	for _, ref := range item.Files {
		if ref == nil {
			return nil, fmt.Errorf("gent: native item has a nil file reference")
		}
	}
	return item.Files, nil
}

func (p *attachmentPass) expandNativeItem(item *NativeFileItem) ([]byte, error) {
	refs, err := item.references()
	if err != nil {
		return nil, err
	}
	if item.Exact != nil {
		return p.open(item.Exact)
	}
	var data []byte
	for i, ref := range refs {
		file, err := p.open(ref)
		if err != nil {
			return nil, err
		}
		data = append(data, item.Fragments[i]...)
		data = base64.StdEncoding.AppendEncode(data, file)
	}
	return append(data, item.Fragments[len(item.Files)]...), nil
}

func (native *ProviderContinuation) checkFiles(check func(*AttachmentRef) error) error {
	for index, item := range native.FileItems {
		if index < 0 || index >= len(native.Items) || native.Items[index] != nil || item == nil {
			return fmt.Errorf("gent: invalid native attachment item %d", index)
		}
		files, err := item.references()
		if err != nil {
			return err
		}
		for _, ref := range files {
			if err := check(ref); err != nil {
				return err
			}
		}
	}
	return nil
}

func (p *attachmentPass) native(native *ProviderContinuation, parts []ContentPart,
	refusal *ModelRefusal,
) (*ProviderContinuation, bool, error) {
	if native == nil {
		return nil, false, nil
	}
	if p.expand {
		if len(native.FileItems) == 0 {
			return native, false, nil
		}
		items, err := p.nativeItems(native)
		return &ProviderContinuation{Provider: native.Provider, Items: items}, true, err
	}
	// A caller can resubmit a saved native item. A new reference must pass the same check
	// as an ordinary file part before admission or delivery to a Live subscriber.
	if err := native.checkFiles(func(ref *AttachmentRef) error {
		_, _, err := p.part(ref)
		return err
	}); err != nil {
		return nil, false, err
	}
	if len(p.known) == 0 {
		return native, false, nil
	}
	// Prefer the files belonging to this message over identical bytes in a request,
	// another message or a different choice. Native-only messages use the whole pass.
	p.local, p.next = nil, nil
	remember := func(part ContentPart) {
		ref, ok := part.(*AttachmentRef)
		if !ok || len(p.known[ref.SHA256]) < 2 {
			return
		}
		if p.local == nil {
			p.local = make(map[string][]*AttachmentRef)
		}
		saved := *ref
		p.local[ref.SHA256] = append(p.local[ref.SHA256], &saved)
	}
	visitContent(parts, remember)
	if refusal != nil {
		visitContent(refusal.Content, remember)
	}
	var result *ProviderContinuation
	for i, raw := range native.Items {
		item, err := p.splitNativeItem(raw)
		if err != nil {
			return nil, false, err
		}
		if item == nil {
			continue
		}
		if result == nil {
			copy := *native
			copy.Items = slices.Clone(native.Items)
			copy.FileItems = make(map[int]*NativeFileItem, len(native.FileItems)+1)
			for index, existing := range native.FileItems {
				copy.FileItems[index] = existing
			}
			result = &copy
		}
		result.Items[i], result.FileItems[i] = nil, item
	}
	if result == nil {
		return native, false, nil
	}
	return result, true, nil
}

func (p *attachmentPass) splitNativeItem(raw json.RawMessage) (*NativeFileItem, error) {
	var item *NativeFileItem
	last := 0
	for i := 0; i < len(raw); i++ {
		if raw[i] != '"' {
			continue
		}
		start := i
		for i++; i < len(raw) && raw[i] != '"'; i++ {
			if raw[i] == '\\' {
				i++
			}
		}
		if i >= len(raw) {
			return nil, fmt.Errorf("gent: incomplete string in native response")
		}
		token := raw[start+1 : i]
		plain := token
		escaped := bytes.IndexByte(token, '\\') >= 0
		if escaped {
			var value string
			if err := json.Unmarshal(raw[start:i+1], &value); err != nil {
				return nil, err
			}
			plain = []byte(value)
		}
		if bytes.HasPrefix(plain, []byte("data:")) {
			if at := bytes.Index(plain, []byte(";base64,")); at >= 0 {
				plain = plain[at+len(";base64,"):]
			}
		}
		// Go and provider JSON can retain base64 line breaks. The decoder ignores them.
		// Use the same length for the candidate filter before saving the exact spelling.
		length := len(plain)
		if escaped {
			length -= bytes.Count(plain, []byte{'\r'}) + bytes.Count(plain, []byte{'\n'})
		}
		size := base64.StdEncoding.DecodedLen(length)
		if len(plain) == 0 || !p.lengths[size] &&
			!p.lengths[size-1] && !p.lengths[size-2] {
			continue
		}
		data, err := base64.StdEncoding.AppendDecode(nil, plain)
		if err != nil {
			continue
		}
		ref := p.nativeMatch(data)
		if ref == nil || ref.SizeBytes != len(data) {
			continue
		}
		if escaped || strings.ContainsAny(string(plain), "\r\n") ||
			!bytes.Equal(plain, base64.StdEncoding.AppendEncode(nil, data)) {
			exact, err := p.put(BinaryContent{MIMEType: "application/json", Data: raw})
			return &NativeFileItem{Exact: exact}, err
		}
		if item == nil {
			item = &NativeFileItem{}
		}
		item.Fragments = append(item.Fragments, bytes.Clone(raw[last:i-len(plain)]))
		item.Files = append(item.Files, ref)
		last = i
	}
	if item != nil {
		item.Fragments = append(item.Fragments, bytes.Clone(raw[last:]))
	}
	return item, nil
}
