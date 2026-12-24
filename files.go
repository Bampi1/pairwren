package main

import (
	"archive/zip"
	"bytes"
	"crypto/rand"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode"
)

const (
	maxFileBytes   = 50 << 20
	maxFilesSent   = 10 // with one message from the user
	maxOfficeText  = 2 << 20
	attachmentsDir = "attachments"
)

// uploads holds files the user added to a message that is not sent yet. They
// share the pictures' folder, which is deleted when the app closes.
type uploads struct {
	dir string
	mu  sync.Mutex
	ids map[string]string // id to file name
}

func newUploads(dir string) (*uploads, error) {
	dir = filepath.Join(dir, "files")
	return &uploads{dir: dir, ids: map[string]string{}}, os.Mkdir(dir, 0o700)
}

func (u *uploads) add(name string, r io.Reader) (id, clean string, err error) {
	id, clean = strings.ToLower(rand.Text()), cleanName(name)
	path := filepath.Join(u.dir, id)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", "", err
	}
	n, err := io.Copy(f, io.LimitReader(r, maxFileBytes+1))
	err = errors.Join(err, f.Close())
	if err == nil && n > maxFileBytes {
		err = fmt.Errorf("%s is larger than 50 MB. Put it in the project folder instead.", clean)
	}
	if err != nil {
		os.Remove(path)
		return "", "", err
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	u.ids[id] = clean
	return id, clean, nil
}

var (
	badInName     = regexp.MustCompile(`[<>:"/\\|?*]`)
	windowsDevice = regexp.MustCompile(`(?i)^(con|prn|aux|nul|com[0-9¹²³]|lpt[0-9¹²³]|conin\$|conout\$)\s*(\.|$)`)
)

// cleanName makes a name that is safe to create on Windows.
func cleanName(name string) string {
	name = name[strings.LastIndexAny(name, `/\`)+1:]
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == unicode.ReplacementChar {
			return -1
		}
		return r
	}, name)
	name = strings.TrimRight(strings.TrimSpace(badInName.ReplaceAllString(name, "_")), ". ")
	if r := []rune(name); len(r) > 100 {
		ext := []rune(filepath.Ext(name))
		if len(ext) > 12 {
			ext = nil
		}
		name = strings.TrimSpace(string(r[:100-len(ext)])) + string(ext)
	}
	if name == "" {
		return "file"
	}
	if windowsDevice.MatchString(name) {
		return "_" + name
	}
	return name
}

// place copies uploads into the project's attachments folder, where both agents
// can read them and the project can use them. It never replaces a file. claim is
// told about each path before it is written.
func (u *uploads) place(dir string, ids []string, claim func(string)) ([]string, error) {
	if len(ids) > maxFilesSent {
		return nil, fmt.Errorf("You can send up to %d files at a time.", maxFilesSent)
	}
	names := make([]string, len(ids))
	u.mu.Lock()
	for i, id := range ids {
		names[i] = u.ids[id]
	}
	u.mu.Unlock()
	if slices.Contains(names, "") {
		return nil, errors.New("One of the files is no longer here. Add it again.")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if err := root.Mkdir(attachmentsDir, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, err
	}
	var out []string
	for i, id := range ids {
		data, err := os.ReadFile(filepath.Join(u.dir, id))
		if err != nil {
			return nil, errors.New("One of the files is no longer here. Add it again.")
		}
		path, err := placeOne(root, names[i], data, claim)
		if err != nil {
			return nil, fmt.Errorf("Pairwren could not put %s in the project's attachments folder (%w).", names[i], err)
		}
		out = append(out, path)
		// The agents cannot open Office files, so they get the text next to it.
		if text := officeText(names[i], data); text != "" {
			if p, err := placeOne(root, filepath.Base(path)+".txt", []byte(text), claim); err == nil {
				out = append(out, p)
			}
		}
	}
	return out, nil
}

func placeOne(root *os.Root, name string, data []byte, claim func(string)) (string, error) {
	ext := filepath.Ext(name)
	for n := 1; n < 1000; n++ {
		try := name
		if n > 1 {
			try = fmt.Sprintf("%s (%d)%s", strings.TrimSuffix(name, ext), n, ext)
		}
		path := attachmentsDir + "/" + try
		if info, err := root.Lstat(path); err == nil {
			if info.Mode().IsRegular() && info.Size() == int64(len(data)) {
				if have, err := root.ReadFile(path); err == nil && bytes.Equal(have, data) {
					return path, nil // sent before
				}
			}
			continue
		}
		claim(path)
		f, err := root.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		_, err = f.Write(data)
		if err = errors.Join(err, f.Close()); err != nil {
			root.Remove(path) // made just now, by the line above
			return "", err
		}
		return path, nil
	}
	return "", errors.New("there are too many files with this name")
}

// withFiles tells the agents where the user's files are. The content is not
// part of the message, so a big file costs nothing until it is opened.
func withFiles(text string, paths []string) string {
	if len(paths) == 0 {
		return text
	}
	return strings.TrimSpace(text + "\n\n(The user attached these files, which are now in the project folder. Open only what you need of them, and do not change them unless asked:\n- " +
		strings.Join(paths, "\n- ") + "\nA .txt next to an Office file holds its text.)")
}

var numberInName = regexp.MustCompile(`\d+`)

// officeText returns the text of a Word, PowerPoint or Excel file, or "".
func officeText(name string, data []byte) string {
	var parts *regexp.Regexp
	kind := strings.ToLower(filepath.Ext(name))
	switch kind {
	case ".docx", ".docm":
		parts = regexp.MustCompile(`^word/document\.xml$`)
	case ".pptx", ".pptm":
		parts = regexp.MustCompile(`^ppt/slides/slide\d+\.xml$`)
	case ".xlsx", ".xlsm":
		parts = regexp.MustCompile(`^xl/worksheets/sheet\d+\.xml$`)
	default:
		return ""
	}
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return ""
	}
	var shared []string
	var files []*zip.File
	for _, f := range z.File {
		if parts.MatchString(f.Name) {
			files = append(files, f)
		} else if f.Name == "xl/sharedStrings.xml" && strings.HasPrefix(kind, ".xls") {
			shared = sharedStrings(f)
		}
	}
	number := func(f *zip.File) int { n, _ := strconv.Atoi(numberInName.FindString(f.Name)); return n }
	slices.SortStableFunc(files, func(a, b *zip.File) int { return number(a) - number(b) })
	var out strings.Builder
	for _, f := range files {
		if out.Len() > maxOfficeText {
			break
		}
		switch kind[1] {
		case 'p':
			fmt.Fprintf(&out, "--- Slide %d ---\n", number(f))
		case 'x':
			fmt.Fprintf(&out, "--- Sheet %d (cells are separated by tabs) ---\n", number(f))
			sheetText(f, shared, &out)
			continue
		}
		paragraphs(f, &out)
	}
	if strings.TrimSpace(out.String()) == "" {
		return ""
	}
	text := out.String()
	if len(text) > maxOfficeText {
		text = strings.ToValidUTF8(text[:maxOfficeText], "") + "\n\n(The rest is left out, because the file is very long.)\n"
	}
	return text
}

// eachToken reads the XML in one part of an Office file. The limit is there
// because a small file can unpack to an enormous one.
func eachToken(f *zip.File, each func(xml.Token) bool) {
	r, err := f.Open()
	if err != nil {
		return
	}
	defer r.Close()
	d := xml.NewDecoder(io.LimitReader(r, 64<<20))
	for {
		t, err := d.Token()
		if err != nil || !each(t) {
			return
		}
	}
}

func paragraphs(f *zip.File, out *strings.Builder) {
	in := false
	eachToken(f, func(t xml.Token) bool {
		switch t := t.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "t":
				in = true
			case "tab":
				out.WriteByte('\t')
			case "br":
				out.WriteByte('\n')
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "t":
				in = false
			case "p":
				out.WriteByte('\n')
			}
		case xml.CharData:
			if in {
				out.Write(t)
			}
		}
		return out.Len() <= maxOfficeText
	})
}

func sharedStrings(f *zip.File) []string {
	var all []string
	var one strings.Builder
	in, hint, size := false, false, 0
	eachToken(f, func(t xml.Token) bool {
		switch t := t.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "si":
				one.Reset()
			case "rPh": // reading aids for Japanese, not part of the text
				hint = true
			case "t":
				in = !hint
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "si":
				all = append(all, one.String())
			case "rPh":
				hint = false
			case "t":
				in = false
			}
		case xml.CharData:
			if in {
				one.Write(t)
				size += len(t)
			}
		}
		return size <= 16<<20
	})
	return all
}

var cellSpace = strings.NewReplacer("\t", " ", "\r", " ", "\n", " ")

func sheetText(f *zip.File, shared []string, out *strings.Builder) {
	var value strings.Builder
	kind, in, column, at := "", false, 0, 0
	eachToken(f, func(t xml.Token) bool {
		switch t := t.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "row":
				at = 0
			case "c":
				kind, column = "", at
				value.Reset()
				for _, a := range t.Attr {
					switch a.Name.Local {
					case "t":
						kind = a.Value
					case "r":
						if c := columnOf(a.Value); c >= at && c < 16384 {
							column = c
						}
					}
				}
			case "v", "t":
				in = true
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "v", "t":
				in = false
			case "c":
				s := value.String()
				if kind == "s" {
					i, err := strconv.Atoi(strings.TrimSpace(s))
					if s = ""; err == nil && i >= 0 && i < len(shared) {
						s = shared[i]
					}
				}
				if s != "" {
					out.WriteString(strings.Repeat("\t", column-at))
					out.WriteString(cellSpace.Replace(s))
					at = column
				}
			case "row":
				out.WriteByte('\n')
			}
		case xml.CharData:
			if in {
				value.Write(t)
			}
		}
		return out.Len() <= maxOfficeText
	})
}

// columnOf turns the letters of a cell name such as "AB12" into 27.
func columnOf(cell string) int {
	n := 0
	for _, r := range cell {
		if r < 'A' || r > 'Z' || n > 1<<20 {
			break
		}
		n = n*26 + int(r-'A') + 1
	}
	return n - 1
}
