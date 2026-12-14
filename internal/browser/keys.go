package browser

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"
)

type keyDef struct {
	key, code string
	vk        int
	text      string
}

var namedKeys = map[string]keyDef{
	"Enter": {"Enter", "Enter", 13, "\r"}, "Tab": {"Tab", "Tab", 9, ""}, "Escape": {"Escape", "Escape", 27, ""},
	"Backspace": {"Backspace", "Backspace", 8, ""}, "Delete": {"Delete", "Delete", 46, ""},
	"ArrowUp": {"ArrowUp", "ArrowUp", 38, ""}, "ArrowDown": {"ArrowDown", "ArrowDown", 40, ""},
	"ArrowLeft": {"ArrowLeft", "ArrowLeft", 37, ""}, "ArrowRight": {"ArrowRight", "ArrowRight", 39, ""},
	"Home": {"Home", "Home", 36, ""}, "End": {"End", "End", 35, ""}, "PageUp": {"PageUp", "PageUp", 33, ""},
	"PageDown": {"PageDown", "PageDown", 34, ""}, "Space": {" ", "Space", 32, " "},
}

var modBits = map[string]int{"Alt": 1, "Control": 2, "Ctrl": 2, "Meta": 4, "Cmd": 4, "Shift": 8}

// parseKey reads "Enter", "a", "Shift+Tab", "Control+a".
func parseKey(s string) (keyDef, int, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return keyDef{}, 0, fmt.Errorf("key is empty")
	}
	parts := []string{s}
	if len(s) > 1 && strings.Contains(s, "+") {
		parts = strings.Split(s, "+")
	}
	mods := 0
	for _, p := range parts[:len(parts)-1] {
		b, ok := modBits[p]
		if !ok {
			return keyDef{}, 0, fmt.Errorf("unknown modifier %q (use Alt, Control, Meta or Shift)", p)
		}
		mods |= b
	}
	k := parts[len(parts)-1]
	if d, ok := namedKeys[k]; ok {
		return d, mods, nil
	}
	if len(k) >= 2 && k[0] == 'F' { // F1..F12
		var n int
		if _, err := fmt.Sscanf(k, "F%d", &n); err == nil && n >= 1 && n <= 12 {
			return keyDef{k, k, 111 + n, ""}, mods, nil
		}
	}
	if utf8.RuneCountInString(k) == 1 {
		r, _ := utf8.DecodeRuneInString(k)
		d := keyDef{key: k, text: k}
		switch {
		case r >= 'a' && r <= 'z':
			d.code, d.vk = "Key"+strings.ToUpper(k), int(r-'a'+'A')
		case r >= 'A' && r <= 'Z':
			d.code, d.vk = "Key"+k, int(r)
		case r >= '0' && r <= '9':
			d.code, d.vk = "Digit"+k, int(r)
		}
		if mods&(2|4) != 0 { // shortcuts type nothing
			d.text = ""
		}
		return d, mods, nil
	}
	return keyDef{}, 0, fmt.Errorf("unknown key %q (use Enter, Tab, Escape, Backspace, Delete, arrows, Home, End, PageUp, PageDown, Space, F1-F12, a single character, or Modifier+Key)", k)
}

func pressKey(ctx context.Context, d Driver, tab, key string) error {
	k, mods, err := parseKey(key)
	if err != nil {
		return err
	}
	down := map[string]any{"type": "keyDown", "key": k.key, "code": k.code, "windowsVirtualKeyCode": k.vk, "modifiers": mods}
	if k.text != "" {
		down["text"] = k.text
	} else {
		down["type"] = "rawKeyDown"
	}
	if err := d.CDP(ctx, tab, "Input.dispatchKeyEvent", down, nil); err != nil {
		return err
	}
	return d.CDP(ctx, tab, "Input.dispatchKeyEvent", map[string]any{"type": "keyUp", "key": k.key, "code": k.code, "windowsVirtualKeyCode": k.vk, "modifiers": mods}, nil)
}
