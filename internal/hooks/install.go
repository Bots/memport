package hooks

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// claudeMarker identifies hook entries memport owns, so install is
// idempotent and uninstall never touches anyone else's hooks.
const claudeMarker = " hook claude-code "

// ClaudeEvents maps Claude Code hook events to `memport hook
// claude-code <event>` arguments.
var ClaudeEvents = []struct {
	Event, Arg string
	Timeout    int
}{
	{"UserPromptSubmit", "prompt", 10},
	{"Stop", "stop", 30},
	{"PreCompact", "pre-compact", 30},
}

// ShellQuote quotes s for a POSIX shell.
func ShellQuote(s string) string {
	if s != "" && strings.IndexFunc(s, func(r rune) bool {
		return !(r == '/' || r == '.' || r == '-' || r == '_' || r == ':' || r == '~' ||
			r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9')
	}) < 0 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// Target is where installed hooks send memory: a local root
// (Root, or "" for $MEMPORT_HOME / ~/.memport at run time) or a
// memport-web server (Remote + TokenFile).
type Target struct {
	Root      string
	Remote    string
	TokenFile string
}

func (t Target) flags() string {
	var f string
	if t.Remote != "" {
		f += " --remote " + ShellQuote(t.Remote) + " --token-file " + ShellQuote(t.TokenFile)
	} else if t.Root != "" {
		f += " --root " + ShellQuote(t.Root)
	}
	return f
}

// ClaudeCommand is the shell command Claude Code runs for one event.
// The token itself is never written into settings.json, only the
// path of the file holding it.
func ClaudeCommand(binary string, target Target, arg string) string {
	return ShellQuote(binary) + claudeMarker + arg + target.flags()
}

// object is a JSON object that keeps its keys in file order, so
// rewriting settings.json only changes the part we own.
type object struct {
	keys []string
	vals map[string]json.RawMessage
}

func parseObject(data []byte) (*object, error) {
	o := &object{vals: map[string]json.RawMessage{}}
	if len(bytes.TrimSpace(data)) == 0 {
		return o, nil
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return nil, fmt.Errorf("not a JSON object")
	}
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return nil, err
		}
		k := kt.(string)
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, err
		}
		if _, dup := o.vals[k]; !dup {
			o.keys = append(o.keys, k)
		}
		o.vals[k] = v
	}
	return o, nil
}

func (o *object) set(k string, v json.RawMessage) {
	if _, ok := o.vals[k]; !ok {
		o.keys = append(o.keys, k)
	}
	o.vals[k] = v
}

func (o *object) del(k string) {
	if _, ok := o.vals[k]; !ok {
		return
	}
	delete(o.vals, k)
	for i, key := range o.keys {
		if key == k {
			o.keys = append(o.keys[:i], o.keys[i+1:]...)
			break
		}
	}
}

func (o *object) marshal() ([]byte, error) {
	var b bytes.Buffer
	b.WriteString("{")
	for i, k := range o.keys {
		if i > 0 {
			b.WriteString(",")
		}
		kb, _ := json.Marshal(k)
		b.Write(kb)
		b.WriteString(":")
		b.Write(o.vals[k])
	}
	b.WriteString("}")
	var out bytes.Buffer
	if err := json.Indent(&out, b.Bytes(), "", "  "); err != nil {
		return nil, err
	}
	out.WriteString("\n")
	return out.Bytes(), nil
}

type hookCmd struct {
	Type    string `json:"type"`
	Command string `json:"command"`
	Timeout int    `json:"timeout,omitempty"`
}

// stripOurs removes memport-owned commands from one event's matcher
// groups, dropping groups left empty. Other fields of a group (and
// other people's commands) pass through untouched.
func stripOurs(raw json.RawMessage) ([]json.RawMessage, error) {
	var groups []json.RawMessage
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &groups); err != nil {
			return nil, err
		}
	}
	var out []json.RawMessage
	for _, g := range groups {
		obj, err := parseObject(g)
		if err != nil {
			return nil, err
		}
		var cmds []json.RawMessage
		if h, ok := obj.vals["hooks"]; ok {
			if err := json.Unmarshal(h, &cmds); err != nil {
				return nil, err
			}
		}
		var keep []json.RawMessage
		for _, c := range cmds {
			var hc hookCmd
			_ = json.Unmarshal(c, &hc)
			if strings.Contains(hc.Command, claudeMarker) {
				continue
			}
			keep = append(keep, c)
		}
		if len(cmds) > 0 && len(keep) == 0 {
			continue
		}
		if len(keep) != len(cmds) {
			kb, _ := json.Marshal(keep)
			obj.set("hooks", kb)
		}
		ob, err := obj.marshal()
		if err != nil {
			return nil, err
		}
		out = append(out, bytes.TrimSpace(ob))
	}
	return out, nil
}

// UpdateClaudeSettings returns settings (a settings.json body, maybe
// empty) with memport's hooks added (install=true) or removed. Any
// existing memport entries are replaced, so running it twice is safe;
// other keys and other hooks are left as they were.
func UpdateClaudeSettings(settings []byte, binary string, target Target, install bool) ([]byte, error) {
	top, err := parseObject(settings)
	if err != nil {
		return nil, fmt.Errorf("settings.json: %w", err)
	}
	hooksObj, err := parseObject(top.vals["hooks"])
	if err != nil {
		return nil, fmt.Errorf("settings.json hooks: %w", err)
	}
	for _, ev := range ClaudeEvents {
		groups, err := stripOurs(hooksObj.vals[ev.Event])
		if err != nil {
			return nil, fmt.Errorf("settings.json hooks.%s: %w", ev.Event, err)
		}
		if install {
			g, _ := json.Marshal(map[string]any{
				"hooks": []hookCmd{{Type: "command", Command: ClaudeCommand(binary, target, ev.Arg), Timeout: ev.Timeout}},
			})
			groups = append(groups, g)
		}
		if len(groups) == 0 {
			hooksObj.del(ev.Event)
			continue
		}
		gb, _ := json.Marshal(groups)
		hooksObj.set(ev.Event, gb)
	}
	if len(hooksObj.keys) == 0 {
		top.del("hooks")
	} else {
		hb, err := hooksObj.marshal()
		if err != nil {
			return nil, err
		}
		top.set("hooks", hb)
	}
	return top.marshal()
}

// WriteFileWithBackup writes data to path, first copying an existing
// file to path+".memport-bak". Returns the backup path ("" if none).
func WriteFileWithBackup(path string, data []byte) (string, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}
	mode := os.FileMode(0o644)
	backup := ""
	if old, err := os.ReadFile(path); err == nil {
		if bytes.Equal(old, data) {
			return "", nil
		}
		if st, err := os.Stat(path); err == nil {
			mode = st.Mode().Perm()
		}
		backup = path + ".memport-bak"
		if err := os.WriteFile(backup, old, mode); err != nil {
			return "", err
		}
	}
	tmp := path + ".memport-tmp"
	if err := os.WriteFile(tmp, data, mode); err != nil {
		return "", err
	}
	return backup, os.Rename(tmp, path)
}
