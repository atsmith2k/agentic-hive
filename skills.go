package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"mime"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Skills are the hive's own how-to guides, served to MCP clients through the
// Skills extension (io.modelcontextprotocol/skills): each file under skills/
// is a resource at skill://<directory>/<file>, read with resources/read, and
// skills/list and skills/get describe each skill with a digest per file.
//
// The files are compiled in, so what a hive serves changes only with its
// build, and every hive of one version serves the same bytes.

const skillsExtension = "io.modelcontextprotocol/skills"

// Limits the extension sets for one skill, and the smaller one Claude Code
// applies to a text file. A skill over any of them would not load.
const (
	maxSkillFiles    = 512
	maxSkillBytes    = 16 << 20
	maxSkillFileSize = 100_000
)

type skillFile struct {
	URI    string
	Name   string // path inside the skill, for example references/data.md
	Mime   string
	Body   []byte
	Digest string // sha256:<hex> of Body
}

type skill struct {
	URI         string            // of its SKILL.md
	Frontmatter map[string]string // SKILL.md's frontmatter, every field
	Files       []skillFile       // SKILL.md first
}

// skillNameRE is the Agent Skills rule for a name: lowercase letters, digits
// and single hyphens, not at either end.
var skillNameRE = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

var hiveSkills = mustLoadSkills(skillFS, "skills")

func mustLoadSkills(fsys fs.FS, root string) []skill {
	skills, err := loadSkills(fsys, root)
	if err != nil {
		panic("skills: " + err.Error())
	}
	return skills
}

// loadSkills reads every directory under root as one skill and refuses
// anything a host would refuse, so a bad skill fails the build's tests
// instead of failing to load in someone's client.
func loadSkills(fsys fs.FS, root string) ([]skill, error) {
	dirs, err := fs.ReadDir(fsys, root)
	if err != nil {
		return nil, err
	}
	var out []skill
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		name := d.Name()
		sk := skill{URI: "skill://" + name + "/SKILL.md"}
		total := 0
		err := fs.WalkDir(fsys, path.Join(root, name), func(p string, e fs.DirEntry, err error) error {
			if err != nil || e.IsDir() {
				return err
			}
			body, err := fs.ReadFile(fsys, p)
			if err != nil {
				return err
			}
			// A Windows checkout may hold CRLF; serve the same bytes everywhere.
			body = bytes.ReplaceAll(body, []byte("\r\n"), []byte("\n"))
			rel := strings.TrimPrefix(p, path.Join(root, name)+"/")
			if len(body) > maxSkillFileSize {
				return fmt.Errorf("%s/%s is %d bytes; a skill file may be at most %d", name, rel, len(body), maxSkillFileSize)
			}
			total += len(body)
			sum := sha256.Sum256(body)
			sk.Files = append(sk.Files, skillFile{URI: "skill://" + name + "/" + rel, Name: rel, Mime: skillMime(rel),
				Body: body, Digest: "sha256:" + hex.EncodeToString(sum[:])})
			return nil
		})
		if err != nil {
			return nil, err
		}
		sort.SliceStable(sk.Files, func(i, j int) bool {
			if a, b := sk.Files[i].Name == "SKILL.md", sk.Files[j].Name == "SKILL.md"; a != b {
				return a
			}
			return sk.Files[i].Name < sk.Files[j].Name
		})
		if len(sk.Files) == 0 || sk.Files[0].Name != "SKILL.md" {
			return nil, fmt.Errorf("%s has no SKILL.md", name)
		}
		if len(sk.Files) > maxSkillFiles || total > maxSkillBytes {
			return nil, fmt.Errorf("%s is too large: %d files, %d bytes", name, len(sk.Files), total)
		}
		if sk.Frontmatter, err = parseFrontmatter(sk.Files[0].Body); err != nil {
			return nil, fmt.Errorf("%s/SKILL.md: %w", name, err)
		}
		switch desc := sk.Frontmatter["description"]; {
		case sk.Frontmatter["name"] != name:
			return nil, fmt.Errorf("%s/SKILL.md: name is %q; it must equal the directory name", name, sk.Frontmatter["name"])
		case !skillNameRE.MatchString(name) || len(name) > 64:
			return nil, fmt.Errorf("%s is not a valid skill name", name)
		case desc == "" || len(desc) > 1024:
			return nil, fmt.Errorf("%s/SKILL.md: description must be 1-1024 bytes", name)
		}
		out = append(out, sk)
	}
	return out, nil
}

func skillMime(name string) string {
	switch ext := path.Ext(name); ext {
	case ".md":
		return "text/markdown"
	case ".txt", "":
		return "text/plain"
	default:
		if t := mime.TypeByExtension(ext); t != "" {
			return t
		}
		return "application/octet-stream"
	}
}

// parseFrontmatter reads the YAML frontmatter of a SKILL.md. It accepts the
// one shape the hive's skills use, "key: value" lines whose values are plain
// or double-quoted strings, and refuses everything else: the entry a client
// gets must equal what its own YAML parser reads from the file, and a small
// parser can only promise that for a small subset.
func parseFrontmatter(body []byte) (map[string]string, error) {
	text := string(body)
	if !strings.HasPrefix(text, "---\n") {
		return nil, fmt.Errorf("must begin with a --- line")
	}
	head, _, found := strings.Cut(text[4:], "\n---\n")
	if !found {
		return nil, fmt.Errorf("frontmatter has no closing --- line")
	}
	out := map[string]string{}
	for _, line := range strings.Split(head, "\n") {
		key, value, ok := strings.Cut(line, ": ")
		if !ok || !skillNameRE.MatchString(key) {
			return nil, fmt.Errorf("frontmatter line %q is not \"key: value\"", line)
		}
		if _, dup := out[key]; dup {
			return nil, fmt.Errorf("frontmatter repeats %q", key)
		}
		value = strings.TrimSpace(value)
		if strings.HasPrefix(value, `"`) {
			unquoted, err := strconv.Unquote(value)
			if err != nil {
				return nil, fmt.Errorf("frontmatter value of %q is not a valid quoted string", key)
			}
			value = unquoted
		} else if !plainYAMLString(value) {
			return nil, fmt.Errorf("frontmatter value of %q must be quoted: YAML would not read it as that string", key)
		}
		out[key] = value
	}
	return out, nil
}

var yamlNotString = regexp.MustCompile(`(?i)^(~|null|true|false|yes|no|on|off|[-+.]?[0-9][0-9_.,:eE+-]*|[-+]?\.(inf|nan))$`)

// plainYAMLString reports whether an unquoted YAML scalar is read as exactly
// this string.
func plainYAMLString(v string) bool {
	if v == "" || strings.ContainsAny(v[:1], "!&*-?|>'\"%@`#[]{},:") || yamlNotString.MatchString(v) {
		return false
	}
	return !strings.Contains(v, ": ") && !strings.Contains(v, " #") && !strings.HasSuffix(v, ":") && !strings.ContainsAny(v, "\t\r\n")
}

// entry is the Skill object of skills/list and skills/get: a complete
// manifest, so a client can verify every file it later reads.
func (sk skill) entry() map[string]any {
	resources := make([]map[string]any, len(sk.Files))
	for i, f := range sk.Files {
		resources[i] = map[string]any{"uri": f.URI, "digest": f.Digest, "size": len(f.Body)}
	}
	return map[string]any{"uri": sk.URI, "frontmatter": sk.Frontmatter, "resources": resources}
}

func findSkill(uri string) *skill {
	for i := range hiveSkills {
		if hiveSkills[i].URI == uri {
			return &hiveSkills[i]
		}
	}
	return nil
}

func findSkillFile(uri string) *skillFile {
	for i := range hiveSkills {
		for j := range hiveSkills[i].Files {
			if hiveSkills[i].Files[j].URI == uri {
				return &hiveSkills[i].Files[j]
			}
		}
	}
	return nil
}

// skillResources lists every skill file as an ordinary MCP resource, which is
// all a client without the extension sees of them.
func skillResources() []map[string]any {
	out := []map[string]any{}
	for _, sk := range hiveSkills {
		for _, f := range sk.Files {
			r := map[string]any{"uri": f.URI, "name": path.Base(f.Name), "mimeType": f.Mime, "size": len(f.Body)}
			if f.Name == "SKILL.md" {
				r["name"], r["description"] = sk.Frontmatter["name"], sk.Frontmatter["description"]
			}
			out = append(out, r)
		}
	}
	return out
}

func skillEntries() []map[string]any {
	out := make([]map[string]any, len(hiveSkills))
	for i, sk := range hiveSkills {
		out[i] = sk.entry()
	}
	return out
}

// skillPointer is the sentence in the server's instructions that names the
// skills, for a client that loads a skill by URI.
func skillPointer() string {
	uris := make([]string, len(hiveSkills))
	for i, sk := range hiveSkills {
		uris[i] = sk.URI
	}
	return " This server serves its how-to guides as skills: " + strings.Join(uris, ", ") + "."
}
