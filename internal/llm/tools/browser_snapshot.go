package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"

	"github.com/chromedp/cdproto/accessibility"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/dom"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
)

// browserSnapshotMaxChars is the default page size of a snapshot response.
const browserSnapshotMaxChars = 12000

// axNode is the minimal accessibility node the formatter needs. It is
// decoupled from cdproto so the formatting can be tested from fixtures.
type axNode struct {
	ID        string
	Ignored   bool
	Role      string
	Name      string
	Value     string
	Props     map[string]string
	ChildIDs  []string
	BackendID cdp.BackendNodeID
}

// Roles that get a line (and a ref) in a snapshot.
var snapshotInteractiveRoles = map[string]bool{
	"button": true, "link": true, "textbox": true, "searchbox": true, "checkbox": true,
	"radio": true, "combobox": true, "listbox": true, "option": true, "menuitem": true,
	"menuitemcheckbox": true, "menuitemradio": true, "tab": true, "switch": true,
	"slider": true, "spinbutton": true, "treeitem": true, "textarea": true,
}

var snapshotLandmarkRoles = map[string]bool{
	"banner": true, "navigation": true, "main": true, "complementary": true,
	"contentinfo": true, "form": true, "search": true, "region": true, "dialog": true,
	"alertdialog": true, "table": true, "list": true, "heading": true, "img": true,
	"alert": true, "status": true,
}

// axNodesFromCDP converts CDP accessibility nodes.
func axNodesFromCDP(nodes []*accessibility.Node) []axNode {
	out := make([]axNode, 0, len(nodes))
	str := func(v *accessibility.Value) string {
		if v == nil || len(v.Value) == 0 {
			return ""
		}
		var s any
		if json.Unmarshal([]byte(v.Value), &s) != nil {
			return ""
		}
		switch x := s.(type) {
		case string:
			return x
		case nil:
			return ""
		default:
			return fmt.Sprint(x)
		}
	}
	for _, n := range nodes {
		an := axNode{
			ID: string(n.NodeID), Ignored: n.Ignored, Role: str(n.Role), Name: str(n.Name),
			Value: str(n.Value), BackendID: n.BackendDOMNodeID, Props: map[string]string{},
		}
		for _, p := range n.Properties {
			an.Props[string(p.Name)] = str(p.Value)
		}
		for _, c := range n.ChildIDs {
			an.ChildIDs = append(an.ChildIDs, string(c))
		}
		out = append(out, an)
	}
	return out
}

// snapshotEntry is one ref -> DOM node mapping.
type snapshotEntry struct {
	Role, Name string
	BackendID  cdp.BackendNodeID
}

// formatAXSnapshot renders the tree compactly. It returns the full text and the
// ref table. Generic containers, ignored nodes and unnamed static text are
// collapsed (their children are hoisted).
func formatAXSnapshot(nodes []axNode) (string, map[string]snapshotEntry) {
	refs := map[string]snapshotEntry{}
	if len(nodes) == 0 {
		return "", refs
	}
	byID := make(map[string]*axNode, len(nodes))
	for i := range nodes {
		byID[nodes[i].ID] = &nodes[i]
	}
	var sb strings.Builder
	counter := 0
	visited := map[string]bool{}

	var walk func(n *axNode, depth int)
	walk = func(n *axNode, depth int) {
		if visited[n.ID] {
			return
		}
		visited[n.ID] = true
		role := strings.ToLower(n.Role)
		keep := false
		switch {
		case n.Ignored:
		case snapshotInteractiveRoles[role], snapshotLandmarkRoles[role]:
			keep = role != "img" || n.Name != ""
		case role == "statictext" || role == "text":
			keep = strings.TrimSpace(n.Name) != "" && len(n.Name) >= 2
		case role == "paragraph" || role == "listitem" || role == "cell" || role == "row":
			keep = false
		}
		childDepth := depth
		if keep {
			sb.WriteString(strings.Repeat("  ", depth))
			if role == "statictext" || role == "text" {
				sb.WriteString("text " + strconv.Quote(snapTrunc(n.Name, 200)))
			} else {
				if n.BackendID != 0 {
					counter++
					ref := "e" + strconv.Itoa(counter)
					refs[ref] = snapshotEntry{Role: role, Name: n.Name, BackendID: n.BackendID}
					sb.WriteString("[ref=" + ref + "] ")
				}
				sb.WriteString(role)
				if n.Name != "" {
					sb.WriteString(" " + strconv.Quote(snapTrunc(n.Name, 200)))
				}
				switch role {
				case "textbox", "searchbox", "textarea", "combobox", "spinbutton", "slider":
					sb.WriteString(" value=" + strconv.Quote(snapTrunc(n.Value, 100)))
				}
				if role == "heading" && n.Props["level"] != "" {
					sb.WriteString(" level=" + n.Props["level"])
				}
				if role == "link" && n.Props["url"] != "" {
					sb.WriteString(" href=" + n.Props["url"])
				}
				for _, k := range []string{"checked", "expanded", "selected", "disabled", "required"} {
					if v := n.Props[k]; v != "" && v != "false" {
						if v == "true" {
							sb.WriteString(" " + k)
						} else {
							sb.WriteString(" " + k + "=" + v)
						}
					}
				}
			}
			sb.WriteByte('\n')
			childDepth = depth + 1
		}
		for _, cid := range n.ChildIDs {
			if c := byID[cid]; c != nil {
				walk(c, childDepth)
			}
		}
	}
	walk(&nodes[0], 0)
	return sb.String(), refs
}

func snapTrunc(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "…"
}

// pageSnapshot returns the slice [offset, offset+limit) of text cut on line
// boundaries, with a footer telling how to continue.
func pageSnapshot(text string, offset, limit int) string {
	if limit <= 0 {
		limit = browserSnapshotMaxChars
	}
	if offset < 0 {
		offset = 0
	}
	if offset >= len(text) {
		if len(text) == 0 {
			return "(empty accessibility tree)"
		}
		return fmt.Sprintf("(offset %d is past the end of the snapshot, %d chars)", offset, len(text))
	}
	end := offset + limit
	if end >= len(text) {
		return text[offset:]
	}
	if i := strings.LastIndexByte(text[offset:end], '\n'); i > 0 {
		end = offset + i + 1
	}
	return text[offset:end] + fmt.Sprintf("[truncated: %d of %d chars shown; call again with offset=%d]", end, len(text), end)
}

// browserSnapshotStore holds the latest snapshot of one browser session.
type browserSnapshotStore struct {
	mu      sync.Mutex
	version int
	loader  string // page loader id at snapshot time; changes on navigation
	text    string
	refs    map[string]snapshotEntry
}

func (s *browserSnapshotStore) set(loader, text string, refs map[string]snapshotEntry) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.version++
	s.loader, s.text, s.refs = loader, text, refs
	return s.version
}

var errStaleRef = "stale or unknown ref %q: the page changed or no snapshot exists. Take a new snapshot with browser_get_content mode=\"snapshot\" and use the new refs"

// lookup resolves a ref for the given current loader id.
func (s *browserSnapshotStore) lookup(ref, loader string) (snapshotEntry, error) {
	ref = strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(ref), "[ref="), "]")
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.refs[ref]
	if !ok || s.loader != loader {
		return snapshotEntry{}, fmt.Errorf(errStaleRef, ref)
	}
	return e, nil
}

func (s *browserSnapshotStore) cached(loader string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.refs == nil || s.loader != loader {
		return "", false
	}
	return s.text, true
}

func sessionSnapshotStore(ctx context.Context) *browserSnapshotStore {
	sessionID, _ := GetContextValues(ctx)
	globalBrowserRegistry.mu.Lock()
	defer globalBrowserRegistry.mu.Unlock()
	sess, ok := globalBrowserRegistry.sessions[sessionID]
	if !ok {
		return nil
	}
	sess.mu.Lock()
	defer sess.mu.Unlock()
	if sess.snap == nil {
		sess.snap = &browserSnapshotStore{}
	}
	return sess.snap
}

func currentLoaderID(ctx context.Context) (string, error) {
	var id string
	err := chromedp.Run(ctx, chromedp.ActionFunc(func(ctx context.Context) error {
		ft, err := page.GetFrameTree().Do(ctx)
		if err != nil {
			return err
		}
		id = string(ft.Frame.LoaderID)
		return nil
	}))
	return id, err
}

// takeSnapshot builds (or reuses, when offset>0 and the page is unchanged) the
// accessibility snapshot and returns the requested page of it.
func takeSnapshot(ctx, browserCtx context.Context, offset int) (string, error) {
	store := sessionSnapshotStore(ctx)
	if store == nil {
		return "", fmt.Errorf("no browser session")
	}
	loader, err := currentLoaderID(browserCtx)
	if err != nil {
		return "", err
	}
	if offset > 0 {
		if text, ok := store.cached(loader); ok {
			return pageSnapshot(text, offset, browserSnapshotMaxChars), nil
		}
	}
	var nodes []*accessibility.Node
	if err := chromedp.Run(browserCtx, chromedp.ActionFunc(func(ctx context.Context) error {
		var e error
		nodes, e = accessibility.GetFullAXTree().Do(ctx)
		return e
	})); err != nil {
		return "", err
	}
	text, refs := formatAXSnapshot(axNodesFromCDP(nodes))
	v := store.set(loader, text, refs)
	header := fmt.Sprintf("# snapshot v%d (%d refs). Use ref=\"eN\" with browser_click/browser_fill/browser_scroll.\n", v, len(refs))
	return header + pageSnapshot(text, offset, browserSnapshotMaxChars), nil
}

// resolveRef maps a ref to a backend node id, failing with a stale error when
// the page navigated or the node no longer exists.
func resolveRef(ctx, browserCtx context.Context, ref string) (cdp.BackendNodeID, error) {
	if browserSessionIsJSDriven(ctx) {
		return 0, fmt.Errorf("ref is not supported by this browser engine; use selector")
	}
	store := sessionSnapshotStore(ctx)
	if store == nil {
		return 0, fmt.Errorf("no browser session")
	}
	loader, err := currentLoaderID(browserCtx)
	if err != nil {
		return 0, err
	}
	e, err := store.lookup(ref, loader)
	if err != nil {
		return 0, err
	}
	// Verify the node still exists.
	rerr := chromedp.Run(browserCtx, chromedp.ActionFunc(func(ctx context.Context) error {
		_, err := dom.ResolveNode().WithBackendNodeID(e.BackendID).Do(ctx)
		return err
	}))
	if rerr != nil {
		return 0, fmt.Errorf(errStaleRef, ref)
	}
	return e.BackendID, nil
}

// refClickAction scrolls the node into view and clicks its centre.
func refClickAction(id cdp.BackendNodeID, ref string) chromedp.Action {
	return chromedp.ActionFunc(func(ctx context.Context) error {
		if err := dom.ScrollIntoViewIfNeeded().WithBackendNodeID(id).Do(ctx); err != nil {
			return fmt.Errorf(errStaleRef, ref)
		}
		quads, err := dom.GetContentQuads().WithBackendNodeID(id).Do(ctx)
		if err != nil || len(quads) == 0 || len(quads[0]) < 8 {
			return fmt.Errorf("ref %q has no visible box; take a new snapshot", ref)
		}
		q := quads[0]
		x := (q[0] + q[2] + q[4] + q[6]) / 4
		y := (q[1] + q[3] + q[5] + q[7]) / 4
		return chromedp.MouseClickXY(x, y).Do(ctx)
	})
}

// refFillAction focuses the node, optionally clears it, and types the value.
func refFillAction(id cdp.BackendNodeID, ref, value string, clear bool) chromedp.Action {
	return chromedp.ActionFunc(func(ctx context.Context) error {
		if err := dom.Focus().WithBackendNodeID(id).Do(ctx); err != nil {
			return fmt.Errorf(errStaleRef, ref)
		}
		if clear {
			obj, err := dom.ResolveNode().WithBackendNodeID(id).Do(ctx)
			if err != nil {
				return fmt.Errorf(errStaleRef, ref)
			}
			_, _, err = runtime.CallFunctionOn(`function(){ if ('value' in this) { this.value = ''; this.dispatchEvent(new Event('input',{bubbles:true})); } else if (this.isContentEditable) { this.textContent = ''; } }`).
				WithObjectID(obj.ObjectID).Do(ctx)
			if err != nil {
				return err
			}
		}
		return input.InsertText(value).Do(ctx)
	})
}

// refScrollAction scrolls the node into view.
func refScrollAction(id cdp.BackendNodeID, ref string) chromedp.Action {
	return chromedp.ActionFunc(func(ctx context.Context) error {
		if err := dom.ScrollIntoViewIfNeeded().WithBackendNodeID(id).Do(ctx); err != nil {
			return fmt.Errorf(errStaleRef, ref)
		}
		return nil
	})
}
