package plugins

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/dop251/goja"
)

const (
	maxUITree       = 512 * 1024
	maxUINodes      = 2000
	maxUIDepth      = 12
	maxUIText       = 10000
	maxUILabel      = 1000
	maxTabs         = 10
	maxActionBytes  = 256 * 1024
	maxTableCells   = 5000
	maxTableRows    = 1000 // строк во всех таблицах вкладки, включая пустые
	maxOptions      = 200
	maxNotifyPerSec = 5
)

var uiIDRe = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)

// TabInfo — вкладка, зарегистрированная плагином.
type TabInfo struct {
	PluginID string `json:"plugin_id"`
	ID       string `json:"id"`
	Title    string `json:"title"`
}

func (r *runtime) installUI(fpm *goja.Object) *goja.Object {
	ui := r.newObj(fpm, "ui")
	_ = ui.Set("registerTab", r.fn(func(call goja.FunctionCall) goja.Value {
		obj, ok := call.Argument(0).(*goja.Object)
		if !ok {
			r.throw("registerTab: ожидался объект {id, title, render}")
		}
		id, _ := obj.Get("id").Export().(string)
		title, _ := obj.Get("title").Export().(string)
		render, ok := goja.AssertFunction(obj.Get("render"))
		if !uiIDRe.MatchString(id) {
			r.throw("registerTab: некорректный id (A-Za-z0-9_.- до 64)")
		}
		if title == "" || utf8.RuneCountInString(title) > 100 {
			r.throw("registerTab: title обязателен (до 100 символов)")
		}
		if !ok {
			r.throw("registerTab: render должен быть функцией")
		}
		if _, exists := r.tabs[id]; !exists && len(r.tabs) >= maxTabs {
			r.throw("registerTab: слишком много вкладок")
		}
		r.tabs[id] = &tabDef{id: id, title: title, render: render}
		r.m.notify("ui.registerTab", map[string]string{"id": id, "title": title})
		return goja.Undefined()
	}))
	_ = ui.Set("onAction", r.fn(func(call goja.FunctionCall) goja.Value {
		r.actionHandler = r.argFunc(call, 0, "handler")
		return goja.Undefined()
	}))
	_ = ui.Set("refresh", r.fn(func(call goja.FunctionCall) goja.Value {
		id := r.argString(call, 0, "tabId", 64)
		if !uiIDRe.MatchString(id) || r.tabs[id] == nil {
			r.throw("refresh: вкладка %q не зарегистрирована", id)
		}
		r.m.notify("ui.refresh", map[string]string{"tabId": id})
		return goja.Undefined()
	}))
	_ = ui.Set("notify", r.fn(func(call goja.FunctionCall) goja.Value {
		text := r.redact(r.argString(call, 0, "text", 4000))
		if utf8.RuneCountInString(text) > 500 {
			text = string([]rune(text)[:500])
		}
		r.m.notify("ui.notify", map[string]string{"text": text})
		return goja.Undefined()
	}))
	return ui
}

// ---- проверка дерева ----

type uiState struct{ nodes, cells, rows int }

func sanitizeUI(raw []byte) (json.RawMessage, error) {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, fmt.Errorf("render: %w", err)
	}
	st := &uiState{}
	n, err := st.node(v, 1)
	if err != nil {
		return nil, fmt.Errorf("render: %w", err)
	}
	out, err := json.Marshal(n)
	if err != nil {
		return nil, err
	}
	if len(out) > maxUITree {
		return nil, errors.New("render: дерево слишком большое")
	}
	return out, nil
}

func str(m map[string]any, key string, max int, required bool) (string, error) {
	v, ok := m[key]
	if !ok || v == nil {
		if required {
			return "", fmt.Errorf("поле %q обязательно", key)
		}
		return "", nil
	}
	var s string
	switch t := v.(type) {
	case string:
		s = t
	case float64, bool:
		s = fmt.Sprint(t)
	default:
		return "", fmt.Errorf("поле %q должно быть строкой", key)
	}
	if utf8.RuneCountInString(s) > max {
		return "", fmt.Errorf("поле %q слишком длинное", key)
	}
	return s, nil
}

func (s *uiState) node(v any, depth int) (map[string]any, error) {
	if depth > maxUIDepth {
		return nil, errors.New("слишком глубокая вложенность")
	}
	s.nodes++
	if s.nodes > maxUINodes {
		return nil, errors.New("слишком много компонентов")
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, errors.New("компонент должен быть объектом")
	}
	typ, _ := m["type"].(string)
	out := map[string]any{"type": typ}
	setStr := func(key string, max int, required bool) error {
		val, err := str(m, key, max, required)
		if err != nil {
			return fmt.Errorf("%s: %w", typ, err)
		}
		if _, present := m[key]; present || required {
			out[key] = val
		}
		return nil
	}
	setID := func() error {
		id, _ := m["id"].(string)
		if !uiIDRe.MatchString(id) {
			return fmt.Errorf("%s: некорректный id", typ)
		}
		out["id"] = id
		return nil
	}
	var err error
	switch typ {
	case "text":
		err = setStr("text", maxUIText, true)
	case "heading":
		if err = setStr("text", maxUILabel, true); err == nil {
			if lv, ok := m["level"].(float64); ok && lv >= 1 && lv <= 3 {
				out["level"] = int(lv)
			}
		}
	case "button":
		if err = setID(); err == nil {
			err = setStr("label", maxUILabel, true)
		}
	case "input", "textarea":
		if err = setID(); err == nil {
			if err = setStr("label", maxUILabel, true); err == nil {
				if err = setStr("value", maxUIText, false); err == nil {
					err = setStr("placeholder", maxUILabel, false)
				}
			}
		}
	case "checkbox":
		if err = setID(); err == nil {
			if err = setStr("label", maxUILabel, true); err == nil {
				b, _ := m["value"].(bool)
				out["value"] = b
			}
		}
	case "select":
		if err = setID(); err == nil {
			if err = setStr("label", maxUILabel, true); err == nil {
				if err = setStr("value", maxUILabel, false); err == nil {
					err = s.options(m, out)
				}
			}
		}
	case "table":
		err = s.table(m, out)
	case "row", "column":
		arr, _ := m["children"].([]any)
		kids := make([]any, 0, len(arr))
		for _, c := range arr {
			cn, e := s.node(c, depth+1)
			if e != nil {
				return nil, e
			}
			kids = append(kids, cn)
		}
		out["children"] = kids
	default:
		return nil, fmt.Errorf("неизвестный тип компонента %q", typ)
	}
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (s *uiState) options(m, out map[string]any) error {
	arr, ok := m["options"].([]any)
	if !ok || len(arr) > maxOptions {
		return errors.New("select: options должен быть массивом (до 200)")
	}
	opts := make([]any, 0, len(arr))
	for _, o := range arr {
		switch t := o.(type) {
		case string:
			opts = append(opts, map[string]any{"value": t, "label": t})
		case map[string]any:
			val, err := str(t, "value", maxUILabel, true)
			if err != nil {
				return fmt.Errorf("select: %w", err)
			}
			lbl, err := str(t, "label", maxUILabel, false)
			if err != nil {
				return fmt.Errorf("select: %w", err)
			}
			if lbl == "" {
				lbl = val
			}
			opts = append(opts, map[string]any{"value": val, "label": lbl})
		default:
			return errors.New("select: некорректная опция")
		}
	}
	out["options"] = opts
	return nil
}

func (s *uiState) table(m, out map[string]any) error {
	cols, ok := m["columns"].([]any)
	if !ok || len(cols) == 0 || len(cols) > 50 {
		return errors.New("table: columns должен быть непустым массивом (до 50)")
	}
	oc := make([]string, 0, len(cols))
	for _, c := range cols {
		cs, err := str(map[string]any{"c": c}, "c", maxUILabel, true)
		if err != nil {
			return errors.New("table: некорректная колонка")
		}
		oc = append(oc, cs)
	}
	rows, _ := m["rows"].([]any)
	s.rows += len(rows)
	if s.rows > maxTableRows {
		return fmt.Errorf("table: слишком много строк (максимум %d)", maxTableRows)
	}
	orows := make([]any, 0, len(rows))
	for _, r := range rows {
		cells, ok := r.([]any)
		if !ok {
			return errors.New("table: строка должна быть массивом")
		}
		s.cells += len(cells)
		if s.cells > maxTableCells || len(cells) > 50 {
			return errors.New("table: слишком много ячеек")
		}
		oc2 := make([]string, 0, len(cells))
		for _, c := range cells {
			if c == nil {
				oc2 = append(oc2, "")
				continue
			}
			cs, err := str(map[string]any{"c": c}, "c", maxUILabel, true)
			if err != nil {
				return errors.New("table: ячейка должна быть строкой, числом или bool")
			}
			oc2 = append(oc2, strings.ToValidUTF8(cs, ""))
		}
		orows = append(orows, oc2)
	}
	out["columns"] = oc
	out["rows"] = orows
	return nil
}
