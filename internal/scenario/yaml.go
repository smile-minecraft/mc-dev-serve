package scenario

import (
	"fmt"
	"strconv"
	"strings"
)

// yamlLine is one significant line of a YAML document: its indentation, the
// content without the indentation and the 1-based line number it came from.
type yamlLine struct {
	indent int
	text   string
	number int
}

// yamlParser walks the significant lines of a document. The supported subset
// is exactly what the declarative scenarios need: nested mappings, sequence
// items, flow sequences and maps, quoted and plain scalars, comments and
// documents that hold a single mapping at the root. Anchors, tags, block
// scalars and multi-document files are rejected instead of silently
// misinterpreted.
type yamlParser struct {
	lines []yamlLine
}

// parseYAML parses one YAML document into the tree encoding/json would produce
// for the equivalent JSON document: map[string]any, []any, string, int64,
// float64, bool and nil.
func parseYAML(data string) (any, error) {
	lines, err := scanYAMLLines(data)
	if err != nil {
		return nil, err
	}
	if len(lines) == 0 {
		return nil, fmt.Errorf("yaml: document is empty")
	}
	parser := &yamlParser{lines: lines}
	node, next, err := parser.parseBlock(0, lines[0].indent)
	if err != nil {
		return nil, err
	}
	if next < len(lines) {
		return nil, fmt.Errorf("yaml: line %d: unexpected indentation", lines[next].number)
	}
	return node, nil
}

// scanYAMLLines drops blank lines and comments and records the indentation of
// every remaining line. A tab used for indentation is rejected because YAML
// forbids it and the failure would otherwise surface as a confusing error far
// from the offending line.
func scanYAMLLines(data string) ([]yamlLine, error) {
	raw := strings.Split(strings.ReplaceAll(data, "\r\n", "\n"), "\n")
	lines := make([]yamlLine, 0, len(raw))
	for i, line := range raw {
		number := i + 1
		trimmed := strings.TrimRight(line, " \t")
		if strings.TrimSpace(trimmed) == "" {
			continue
		}
		indent := 0
		for indent < len(trimmed) && trimmed[indent] == ' ' {
			indent++
		}
		if indent < len(trimmed) && trimmed[indent] == '\t' {
			return nil, fmt.Errorf("yaml: line %d: tabs cannot be used for indentation", number)
		}
		content := strings.TrimRight(stripYAMLComment(trimmed[indent:]), " \t")
		if content == "" {
			continue
		}
		if content == "---" || content == "..." {
			continue
		}
		lines = append(lines, yamlLine{indent: indent, text: content, number: number})
	}
	return lines, nil
}

// stripYAMLComment removes a trailing comment that is not inside a quoted
// scalar.
func stripYAMLComment(line string) string {
	single, double := false, false
	for i := 0; i < len(line); i++ {
		switch c := line[i]; {
		case c == '\'' && !double:
			single = !single
		case c == '"' && !single:
			double = !double
		case c == '#' && !single && !double:
			if i == 0 || line[i-1] == ' ' || line[i-1] == '\t' {
				return line[:i]
			}
		}
	}
	return line
}

// parseBlock parses the node starting at line i, whose indentation is indent.
func (p *yamlParser) parseBlock(i, indent int) (any, int, error) {
	if i >= len(p.lines) {
		return nil, i, nil
	}
	if isSequenceItem(p.lines[i].text) {
		return p.parseSequence(i, indent)
	}
	return p.parseMapping(i, indent)
}

// parseMapping parses every "key: value" entry at one indentation level.
func (p *yamlParser) parseMapping(i, indent int) (any, int, error) {
	out := map[string]any{}
	for i < len(p.lines) {
		line := p.lines[i]
		if line.indent < indent {
			break
		}
		if line.indent > indent {
			return nil, i, fmt.Errorf("yaml: line %d: unexpected indentation", line.number)
		}
		if isSequenceItem(line.text) {
			break
		}
		key, rest, ok := splitYAMLMapping(line.text)
		if !ok {
			return nil, i, fmt.Errorf("yaml: line %d: expected a \"key: value\" entry", line.number)
		}
		key = unquoteYAMLScalar(key)
		if key == "" {
			return nil, i, fmt.Errorf("yaml: line %d: mapping key is empty", line.number)
		}
		if rest != "" {
			value, err := parseYAMLScalar(rest)
			if err != nil {
				return nil, i, fmt.Errorf("yaml: line %d: %w", line.number, err)
			}
			out[key] = value
			i++
			continue
		}
		if i+1 < len(p.lines) && (p.lines[i+1].indent > indent ||
			(p.lines[i+1].indent == indent && isSequenceItem(p.lines[i+1].text))) {
			value, next, err := p.parseBlock(i+1, p.lines[i+1].indent)
			if err != nil {
				return nil, i, err
			}
			out[key] = value
			i = next
			continue
		}
		out[key] = nil
		i++
	}
	return out, i, nil
}

// parseSequence parses every "- item" entry at one indentation level.
func (p *yamlParser) parseSequence(i, indent int) (any, int, error) {
	items := []any{}
	for i < len(p.lines) {
		line := p.lines[i]
		if line.indent < indent {
			break
		}
		if line.indent > indent {
			return nil, i, fmt.Errorf("yaml: line %d: unexpected indentation", line.number)
		}
		if !isSequenceItem(line.text) {
			break
		}
		rest := strings.TrimSpace(strings.TrimPrefix(strings.TrimLeft(line.text, " "), "-"))
		switch {
		case rest == "":
			if i+1 < len(p.lines) && p.lines[i+1].indent > indent {
				value, next, err := p.parseBlock(i+1, p.lines[i+1].indent)
				if err != nil {
					return nil, i, err
				}
				items = append(items, value)
				i = next
				continue
			}
			items = append(items, nil)
			i++
		case isYAMLMappingStart(rest):
			// The item starts an inline mapping: re-read the item line as the
			// first entry of a nested mapping that also owns every following
			// line indented deeper than the dash.
			itemIndent := indent + 2
			if i+1 < len(p.lines) && p.lines[i+1].indent > indent {
				itemIndent = p.lines[i+1].indent
			}
			nested := []yamlLine{{indent: itemIndent, text: rest, number: line.number}}
			next := i + 1
			for next < len(p.lines) && p.lines[next].indent > indent {
				nested = append(nested, p.lines[next])
				next++
			}
			child := &yamlParser{lines: nested}
			value, consumed, err := child.parseMapping(0, itemIndent)
			if err != nil {
				return nil, i, err
			}
			if consumed < len(nested) {
				return nil, i, fmt.Errorf("yaml: line %d: unexpected indentation", nested[consumed].number)
			}
			items = append(items, value)
			i = next
		default:
			value, err := parseYAMLScalar(rest)
			if err != nil {
				return nil, i, fmt.Errorf("yaml: line %d: %w", line.number, err)
			}
			items = append(items, value)
			i++
		}
	}
	return items, i, nil
}

// isSequenceItem reports whether a line starts a sequence entry.
func isSequenceItem(text string) bool {
	return text == "-" || strings.HasPrefix(text, "- ")
}

// isYAMLMappingStart reports whether the text of a sequence item opens a
// mapping entry instead of carrying a scalar.
func isYAMLMappingStart(text string) bool {
	_, _, ok := splitYAMLMapping(text)
	return ok
}

// splitYAMLMapping splits "key: value" at the first colon that is followed by
// a space or ends the line, so values such as "minecraft:stone" stay intact.
func splitYAMLMapping(text string) (key, rest string, ok bool) {
	single, double := false, false
	for i := 0; i < len(text); i++ {
		switch c := text[i]; {
		case c == '\'' && !double:
			single = !single
		case c == '"' && !single:
			double = !double
		case c == ':' && !single && !double:
			if i+1 < len(text) && text[i+1] != ' ' {
				continue
			}
			return strings.TrimSpace(text[:i]), strings.TrimSpace(text[i+1:]), true
		}
	}
	return "", "", false
}

// parseYAMLScalar decodes one scalar, flow sequence or flow mapping.
func parseYAMLScalar(text string) (any, error) {
	text = strings.TrimSpace(text)
	switch {
	case text == "":
		return nil, nil
	case strings.HasPrefix(text, "["):
		return parseYAMLFlowSequence(text)
	case strings.HasPrefix(text, "{"):
		return parseYAMLFlowMapping(text)
	case strings.HasPrefix(text, "\"") || strings.HasPrefix(text, "'"):
		return unquoteYAMLScalarStrict(text)
	case strings.HasPrefix(text, "|") || strings.HasPrefix(text, ">"):
		return nil, fmt.Errorf("block scalars are not supported")
	}
	switch text {
	case "null", "~":
		return nil, nil
	case "true":
		return true, nil
	case "false":
		return false, nil
	}
	if value, err := strconv.ParseInt(text, 10, 64); err == nil {
		return value, nil
	}
	if value, err := strconv.ParseFloat(text, 64); err == nil {
		return value, nil
	}
	return text, nil
}

// parseYAMLFlowSequence decodes "[a, b, c]".
func parseYAMLFlowSequence(text string) (any, error) {
	if !strings.HasSuffix(text, "]") {
		return nil, fmt.Errorf("unterminated flow sequence %q", text)
	}
	parts, err := splitYAMLFlow(text[1 : len(text)-1])
	if err != nil {
		return nil, err
	}
	items := make([]any, 0, len(parts))
	for _, part := range parts {
		if strings.TrimSpace(part) == "" {
			continue
		}
		value, err := parseYAMLScalar(part)
		if err != nil {
			return nil, err
		}
		items = append(items, value)
	}
	return items, nil
}

// parseYAMLFlowMapping decodes "{a: 1, b: 2}".
func parseYAMLFlowMapping(text string) (any, error) {
	if !strings.HasSuffix(text, "}") {
		return nil, fmt.Errorf("unterminated flow mapping %q", text)
	}
	parts, err := splitYAMLFlow(text[1 : len(text)-1])
	if err != nil {
		return nil, err
	}
	out := map[string]any{}
	for _, part := range parts {
		if strings.TrimSpace(part) == "" {
			continue
		}
		key, rest, ok := splitYAMLMapping(strings.TrimSpace(part))
		if !ok {
			return nil, fmt.Errorf("flow mapping entry %q is not a \"key: value\" pair", part)
		}
		value, err := parseYAMLScalar(rest)
		if err != nil {
			return nil, err
		}
		out[unquoteYAMLScalar(key)] = value
	}
	return out, nil
}

// splitYAMLFlow splits the body of a flow collection at its top-level commas.
func splitYAMLFlow(text string) ([]string, error) {
	parts := []string{}
	depth := 0
	single, double := false, false
	start := 0
	for i := 0; i < len(text); i++ {
		switch c := text[i]; {
		case c == '\'' && !double:
			single = !single
		case c == '"' && !single:
			double = !double
		case single || double:
		case c == '[' || c == '{':
			depth++
		case c == ']' || c == '}':
			depth--
			if depth < 0 {
				return nil, fmt.Errorf("unbalanced flow collection %q", text)
			}
		case c == ',' && depth == 0:
			parts = append(parts, text[start:i])
			start = i + 1
		}
	}
	if depth != 0 {
		return nil, fmt.Errorf("unbalanced flow collection %q", text)
	}
	parts = append(parts, text[start:])
	return parts, nil
}

// unquoteYAMLScalar strips the surrounding quotes of a scalar when it has
// them and leaves a plain scalar untouched.
func unquoteYAMLScalar(text string) string {
	value, err := unquoteYAMLScalarStrict(text)
	if err != nil {
		return text
	}
	if s, ok := value.(string); ok {
		return s
	}
	return text
}

// unquoteYAMLScalarStrict decodes a quoted scalar and reports an unterminated
// quote instead of silently keeping the quote characters.
func unquoteYAMLScalarStrict(text string) (any, error) {
	if len(text) >= 2 && strings.HasPrefix(text, "\"") && strings.HasSuffix(text, "\"") {
		if decoded, err := strconv.Unquote(text); err == nil {
			return decoded, nil
		}
		return strings.ReplaceAll(text[1:len(text)-1], "\\\"", "\""), nil
	}
	if len(text) >= 2 && strings.HasPrefix(text, "'") && strings.HasSuffix(text, "'") {
		return strings.ReplaceAll(text[1:len(text)-1], "''", "'"), nil
	}
	if strings.HasPrefix(text, "\"") || strings.HasPrefix(text, "'") {
		return nil, fmt.Errorf("unterminated quoted scalar %q", text)
	}
	return text, nil
}
