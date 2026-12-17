// Package-level templates contain only application text. Repository names,
// invitations and workflow source are always rendered as ordinary template data.
package localui

import (
	"embed"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"sync"

	"github.com/rx1223/sparemill/internal/store"
)

//go:embed english/*.html
var englishPages embed.FS

type page struct {
	chinese, english *template.Template
}

func NewPage(title, body string) *page {
	type pageSource struct{ name, title string }
	sources := map[string]pageSource{
		"Coordinator · 管理端": {"coordinator", "Coordinator"},
		"Runner · 共享端":      {"runner", "Runner"},
		"运行状态":              {"activity", "Activity"},
		"任务记录":              {"jobs", "Job history"},
		"验收工作流":             {"workflow_setup", "Acceptance workflow"},
		"接入自己的 CI":          {"workflow_connect", "Connect a workflow"},
		"软件更新":              {"updates", "Software updates"},
	}
	source := sources[title]
	en, err := englishPages.ReadFile("english/" + source.name + ".html")
	if err != nil {
		panic(err)
	}
	build := func(language, heading, brand, content string) *template.Template {
		fns := template.FuncMap{"title": func() string { return heading }, "brand": func() string { return brand }, "lang": func() string { return language }, "tr": func(value any) string { return EnglishMessage(fmt.Sprint(value)) }}
		fns["metric"] = func(value *float64, places int) string {
			if value == nil {
				return "—"
			}
			return fmt.Sprintf("%.*f", places, *value)
		}
		return template.Must(template.New("layout").Funcs(fns).Parse(layout + content))
	}
	return &page{build("zh-CN", title, "SpareMill 余力", body), build("en", source.title, "SpareMill", string(en))}
}

// The HTTP boundary selects a language for every page and polling fragment
// in the same request. Direct template previews use the original source.
func (p *page) ExecuteTemplate(w io.Writer, name string, data any) error {
	t := p.chinese
	if lw, ok := w.(*languageWriter); ok && lw.language == "en" {
		t = p.english
	}
	return t.ExecuteTemplate(w, name, data)
}

type languagePreference struct {
	mu             sync.RWMutex
	path, language string
}

func newLanguagePreference(dir string) (*languagePreference, error) {
	p := &languagePreference{path: filepath.Join(dir, "language.json"), language: "en"}
	if err := store.Load(p.path, &p.language); err != nil {
		return nil, err
	}
	if p.language != "zh-CN" {
		p.language = "en"
	}
	return p, nil
}

func (p *languagePreference) current() string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.language
}

var errUnsupportedLanguage = errors.New("Unsupported language")

func (p *languagePreference) set(lang string) error {
	if lang != "en" && lang != "zh-CN" {
		return errUnsupportedLanguage
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := store.Save(p.path, lang); err != nil {
		return err
	}
	p.language = lang
	return nil
}

type languageWriter struct {
	http.ResponseWriter
	language string
}

// Destinations are local, read-only pages. No user-supplied URL is passed
// through the authenticated /open redirect.
func menuDestination(next string) string {
	switch next {
	case "/", "/#runner-resources", "/#repo-setup", "/#activity", "/#devices", "/#sharing-state", "/monitor", "/jobs", "/updates":
		return next
	}
	return "/"
}

func languageReturn(r *http.Request) string {
	u, err := url.Parse(r.Referer())
	if err != nil || u.Scheme != "http" || u.Host != r.Host {
		return "/"
	}
	switch u.Path {
	case "/", "/monitor", "/jobs", "/updates", "/smoke/setup", "/workflows/connect":
		return u.RequestURI()
	}
	return "/"
}

func (p *languagePreference) panel(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/language" {
			if r.Method != http.MethodPost {
				w.Header().Set("Allow", "POST")
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			if err := r.ParseForm(); err != nil {
				http.Error(w, "Invalid language", 400)
				return
			}
			lang := r.PostForm.Get("language")
			err := p.set(lang)
			if errors.Is(err, errUnsupportedLanguage) {
				http.Error(w, "Unsupported language", 400)
				return
			}
			if err != nil {
				http.Error(w, "Unable to save the language preference", 500)
				return
			}
			http.Redirect(w, r, languageReturn(r), http.StatusSeeOther)
			return
		}
		lang := p.current()
		w.Header().Set("Content-Language", lang)
		next.ServeHTTP(&languageWriter{w, lang}, r)
	})
}

func Script(w http.ResponseWriter, source string) {
	if lw, ok := w.(*languageWriter); ok && lw.language == "en" {
		source = englishScript(source)
	}
	_, _ = io.WriteString(w, source)
}

func localMessage(language, zh, en string) string {
	if language == "zh-CN" {
		return zh
	}
	return en
}

func (w *languageWriter) Write(p []byte) (int, error) {
	if w.language == "en" && strings.HasPrefix(w.Header().Get("Content-Type"), "text/plain") {
		message := strings.TrimSuffix(string(p), "\n")
		if translated := EnglishMessage(message); translated != message {
			if strings.HasSuffix(string(p), "\n") {
				translated += "\n"
			}
			_, err := io.WriteString(w.ResponseWriter, translated)
			if err != nil {
				return 0, err
			}
			return len(p), nil
		}
	}
	return w.ResponseWriter.Write(p)
}
