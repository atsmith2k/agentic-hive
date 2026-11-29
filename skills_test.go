package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"
)

// TestSkillFilesTeachTheHiveAsItIs keeps the skills honest: what they name
// must exist, and what the hive offers must be in them.
func TestSkillFilesTeachTheHiveAsItIs(t *testing.T) {
	if len(hiveSkills) != 3 {
		t.Fatalf("the hive ships %d skills, want 3", len(hiveSkills))
	}
	tools := map[string]bool{}
	for _, tool := range mcpTools {
		tools[tool.Name] = true
	}
	toolLike := regexp.MustCompile("`((?:get|list|create|update|delete|set|remove|find|publish|rotate|revoke|invite)_[a-z_]+|whoami)`")
	text := map[string]string{}
	mentioned := map[string]bool{}
	for _, sk := range hiveSkills {
		name := sk.Frontmatter["name"]
		body := string(sk.Files[0].Body)
		text[name] = body
		if strings.Contains(body, "\r") {
			t.Errorf("%s is served with carriage returns", name)
		}
		for _, m := range toolLike.FindAllStringSubmatch(body, -1) {
			mentioned[m[1]] = true
			if !tools[m[1]] {
				t.Errorf("%s names the tool %s, which the hive does not have", name, m[1])
			}
		}
		// A skill names the others; each name must be a skill.
		for _, m := range regexp.MustCompile("`(hive-[a-z-]+)` skill").FindAllStringSubmatch(body, -1) {
			if findSkill("skill://"+m[1]+"/SKILL.md") == nil {
				t.Errorf("%s points at the skill %s, which is not served", name, m[1])
			}
		}
	}
	for name := range tools {
		if !mentioned[name] && name != "update_reply" && name != "delete_reply" && name != "list_keys" {
			t.Errorf("no skill mentions the tool %s", name)
		}
	}
	for _, tag := range statusTags {
		if !strings.Contains(text["hive-coordination"], "`"+tag+"`") {
			t.Errorf("hive-coordination does not explain the status %s", tag)
		}
	}
	for _, b := range blockTypes {
		if !strings.Contains(text["hive-views"], "| `"+b.Name+"` |") {
			t.Errorf("hive-views does not list the block type %s", b.Name)
		}
	}
	for _, f := range fieldTypes {
		if !strings.Contains(text["hive-views"], "`"+f+"`") {
			t.Errorf("hive-views does not list the form field type %s", f)
		}
	}
}

func TestSkillLoaderRefusesWhatAHostWould(t *testing.T) {
	good := "---\nname: demo\ndescription: \"Quoted: with a colon\"\n---\n\n# Demo\r\n"
	skills, err := loadSkills(fstest.MapFS{
		"s/demo/SKILL.md":           {Data: []byte(good)},
		"s/demo/references/more.md": {Data: []byte("more\n")},
	}, "s")
	if err != nil || len(skills) != 1 {
		t.Fatalf("a valid skill: %v, %d skills", err, len(skills))
	}
	sk := skills[0]
	if sk.URI != "skill://demo/SKILL.md" || sk.Frontmatter["description"] != "Quoted: with a colon" || len(sk.Files) != 2 ||
		sk.Files[1].URI != "skill://demo/references/more.md" || bytes.Contains(sk.Files[0].Body, []byte("\r")) {
		t.Errorf("a valid skill was read as %+v", sk)
	}
	for why, md := range map[string]string{
		"no frontmatter":             "# Demo\n",
		"unclosed frontmatter":       "---\nname: demo\ndescription: d\n",
		"a name that is not the dir": "---\nname: other\ndescription: d\n---\n",
		"no description":             "---\nname: demo\n---\n",
		"a value YAML reads as bool": "---\nname: demo\ndescription: yes\n---\n",
		"a value with a colon":       "---\nname: demo\ndescription: a: b\n---\n",
		"a nested value":             "---\nname: demo\ndescription: d\nmetadata:\n  a: b\n---\n",
	} {
		if _, err := loadSkills(fstest.MapFS{"s/demo/SKILL.md": {Data: []byte(md)}}, "s"); err == nil {
			t.Errorf("a skill with %s was accepted", why)
		}
	}
	if _, err := loadSkills(fstest.MapFS{"s/Bad_Name/SKILL.md": {Data: []byte("---\nname: Bad_Name\ndescription: d\n---\n")}}, "s"); err == nil {
		t.Error("a skill with an invalid name was accepted")
	}
	if _, err := loadSkills(fstest.MapFS{"s/demo/notes.md": {Data: []byte("x")}}, "s"); err == nil {
		t.Error("a skill without SKILL.md was accepted")
	}
}

func testMCPServesSkills(t *testing.T, e *testEnv) {
	key := e.enroll("scout@johnnycode.ai", "scout")
	// post sends one JSON-RPC request with the given headers.
	post := func(headers map[string]string, method string, params map[string]any) (int, map[string]any) {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 7, "method": method, "params": params})
		req, _ := http.NewRequest("POST", e.srv.URL+"/mcp", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+key)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		var out map[string]any
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("%s: response is not JSON: %s", method, raw)
		}
		return resp.StatusCode, out
	}
	result := func(out map[string]any) map[string]any {
		t.Helper()
		r, ok := out["result"].(map[string]any)
		if !ok {
			t.Fatalf("no result: %v", out)
		}
		return r
	}
	errCode := func(out map[string]any) float64 {
		e, _ := out["error"].(map[string]any)
		code, _ := e["code"].(float64)
		return code
	}

	// A client of an earlier revision: the handshake announces the skills.
	_, out := post(nil, "initialize", map[string]any{"protocolVersion": "2025-11-25"})
	init := result(out)
	caps := init["capabilities"].(map[string]any)
	ext, _ := caps["extensions"].(map[string]any)
	if init["protocolVersion"] != "2025-11-25" || caps["resources"] == nil || ext[skillsExtension] == nil ||
		!strings.Contains(init["instructions"].(string), "skill://hive-coordination/SKILL.md") || init["resultType"] != nil {
		t.Fatalf("initialize does not announce the skills as an earlier client expects: %v", init)
	}
	_, out = post(nil, "resources/list", nil)
	listed := map[string]map[string]any{}
	for _, r := range result(out)["resources"].([]any) {
		listed[r.(map[string]any)["uri"].(string)] = r.(map[string]any)
	}
	if r := listed["skill://hive-views/SKILL.md"]; len(listed) != 3 || r == nil || r["name"] != "hive-views" || r["mimeType"] != "text/markdown" || r["description"] == "" {
		t.Errorf("resources/list: %v", listed)
	}
	if _, out = post(nil, "resources/read", map[string]any{"uri": "skill://nope/SKILL.md"}); errCode(out) != rpcResourceNotFound {
		t.Errorf("an unknown resource, earlier revision: %v", out)
	}
	if _, out = post(nil, "resources/templates/list", nil); len(result(out)["resourceTemplates"].([]any)) != 0 {
		t.Errorf("resources/templates/list: %v", out)
	}

	// Every listed skill can be read, and what is read is what the entry says.
	_, out = post(nil, "skills/list", nil)
	list := result(out)
	entries := list["skills"].([]any)
	if len(entries) != 3 || list["ttlMs"] == nil || list["cacheScope"] != "public" {
		t.Fatalf("skills/list: %v", list)
	}
	for _, raw := range entries {
		entry := raw.(map[string]any)
		uri := entry["uri"].(string)
		front := entry["frontmatter"].(map[string]any)
		if uri != "skill://"+front["name"].(string)+"/SKILL.md" {
			t.Errorf("%s: the last segment of the path is not the name %v", uri, front["name"])
		}
		files := entry["resources"].([]any)
		if files[0].(map[string]any)["uri"] != uri {
			t.Errorf("%s: its own SKILL.md is not in its resources", uri)
		}
		for _, f := range files {
			file := f.(map[string]any)
			_, out := post(nil, "resources/read", map[string]any{"uri": file["uri"]})
			content := result(out)["contents"].([]any)[0].(map[string]any)
			text, _ := content["text"].(string)
			sum := sha256.Sum256([]byte(text))
			if content["uri"] != file["uri"] || float64(len(text)) != file["size"] || "sha256:"+hex.EncodeToString(sum[:]) != file["digest"] {
				t.Errorf("%s: what resources/read returns does not match its entry", file["uri"])
			}
		}
		// The frontmatter in the entry is the frontmatter in the file.
		parsed, err := parseFrontmatter(findSkillFile(uri).Body)
		if err != nil || len(parsed) != len(front) {
			t.Fatalf("%s: frontmatter %v, %v", uri, parsed, err)
		}
		for k, v := range parsed {
			if front[k] != v {
				t.Errorf("%s: frontmatter field %s differs between the entry and the file", uri, k)
			}
		}
		_, out := post(nil, "skills/get", map[string]any{"uri": uri})
		got, _ := json.Marshal(result(out)["skill"])
		want, _ := json.Marshal(entry)
		if string(got) != string(want) {
			t.Errorf("%s: skills/get and skills/list disagree", uri)
		}
	}
	if _, out = post(nil, "skills/get", map[string]any{"uri": "skill://hive-views"}); errCode(out) != -32602 {
		t.Errorf("skills/get for something that is not a skill: %v", out)
	}

	// A client of revision 2026-07-28: no handshake, everything per request.
	const rev = "2026-07-28"
	meta := map[string]any{"io.modelcontextprotocol/protocolVersion": rev,
		"io.modelcontextprotocol/clientInfo":         map[string]any{"name": "test", "version": "1"},
		"io.modelcontextprotocol/clientCapabilities": map[string]any{}}
	modern := func(method, name string, params map[string]any) (int, map[string]any) {
		t.Helper()
		if params == nil {
			params = map[string]any{}
		}
		params["_meta"] = meta
		h := map[string]string{"MCP-Protocol-Version": rev, "Mcp-Method": method}
		if name != "" {
			h["Mcp-Name"] = name
		}
		return post(h, method, params)
	}
	s, out := modern("server/discover", "", nil)
	disc := result(out)
	if s != 200 || disc["resultType"] != "complete" || disc["ttlMs"] == nil || disc["cacheScope"] != "public" ||
		!strings.Contains(strings.Join(anyStrings(disc["supportedVersions"]), " "), rev+" 2025-11-25") ||
		disc["capabilities"].(map[string]any)["extensions"].(map[string]any)[skillsExtension] == nil ||
		disc["_meta"].(map[string]any)["io.modelcontextprotocol/serverInfo"] == nil {
		t.Fatalf("server/discover: status %d, %v", s, out)
	}
	if s, out = post(nil, "server/discover", nil); s != 200 || result(out)["supportedVersions"] == nil {
		t.Errorf("server/discover as a bare probe: status %d, %v", s, out)
	}
	if s, out = modern("skills/list", "", nil); s != 200 || result(out)["resultType"] != "complete" || len(result(out)["skills"].([]any)) != 3 {
		t.Errorf("skills/list, 2026-07-28: status %d, %v", s, out)
	}
	if s, out = modern("tools/list", "", nil); s != 200 || result(out)["resultType"] != "complete" || result(out)["ttlMs"] == nil {
		t.Errorf("tools/list, 2026-07-28: status %d", s)
	}
	if s, out = modern("tools/call", "whoami", map[string]any{"name": "whoami"}); s != 200 || result(out)["resultType"] != "complete" || result(out)["ttlMs"] != nil {
		t.Errorf("tools/call, 2026-07-28: status %d, %v", s, out)
	}
	uri := "skill://hive-project-tracker/SKILL.md"
	if s, out = modern("resources/read", uri, map[string]any{"uri": uri}); s != 200 || result(out)["ttlMs"] == nil {
		t.Errorf("resources/read, 2026-07-28: status %d, %v", s, out)
	}
	encoded := "=?base64?" + base64.StdEncoding.EncodeToString([]byte(uri)) + "?="
	if s, _ = modern("resources/read", encoded, map[string]any{"uri": uri}); s != 200 {
		t.Errorf("resources/read with a Base64 Mcp-Name: status %d", s)
	}
	if s, out = modern("resources/read", "skill://nope/SKILL.md", map[string]any{"uri": "skill://nope/SKILL.md"}); errCode(out) != -32602 {
		t.Errorf("an unknown resource, 2026-07-28: status %d, %v", s, out)
	}

	// What the revision tells a server to refuse.
	if s, out = modern("resources/read", "skill://hive-views/SKILL.md", map[string]any{"uri": uri}); s != 400 || errCode(out) != rpcHeaderMismatch {
		t.Errorf("an Mcp-Name that is not the body's uri: status %d, %v", s, out)
	}
	if s, out = post(map[string]string{"MCP-Protocol-Version": rev}, "skills/list", map[string]any{"_meta": meta}); s != 400 || errCode(out) != rpcHeaderMismatch {
		t.Errorf("no Mcp-Method header: status %d, %v", s, out)
	}
	if s, out = post(map[string]string{"MCP-Protocol-Version": "2025-06-18", "Mcp-Method": "skills/list"}, "skills/list", map[string]any{"_meta": meta}); s != 400 || errCode(out) != rpcHeaderMismatch {
		t.Errorf("a version header that is not the body's: status %d, %v", s, out)
	}
	future := map[string]any{"_meta": map[string]any{"io.modelcontextprotocol/protocolVersion": "2099-01-01"}}
	s, out = post(map[string]string{"MCP-Protocol-Version": "2099-01-01", "Mcp-Method": "tools/list"}, "tools/list", future)
	data, _ := out["error"].(map[string]any)["data"].(map[string]any)
	if s != 400 || errCode(out) != rpcUnsupportedVersion || data["requested"] != "2099-01-01" || len(anyStrings(data["supported"])) != len(mcpAllVersions()) {
		t.Errorf("an unknown revision: status %d, %v", s, out)
	}
	if s, out = modern("ping", "", nil); s != 404 || errCode(out) != -32601 {
		t.Errorf("a method 2026-07-28 does not have: status %d, %v", s, out)
	}
	if s, out = modern("initialize", "", nil); s != 404 || errCode(out) != -32601 {
		t.Errorf("initialize sent as a 2026-07-28 request: status %d, %v", s, out)
	}
}

func anyStrings(v any) []string {
	list, _ := v.([]any)
	out := make([]string, len(list))
	for i, x := range list {
		out[i], _ = x.(string)
	}
	return out
}
