//go:build windows && (amd64 || arm64 || loong64)

package text

import (
	"runtime"
	"slices"
	"testing"

	"golang.org/x/image/font/gofont/gomono"
)

// Each engine's in-memory loader reads a font's data where the app keeps
// it, through the owner register gives it (fontData), rather than copying
// it: a copy an engine, as each Tester's has, grew a test process by a
// large font's size a Tester (#1902). DirectWrite holds the owner of the
// data it does not copy, once more for each engine, and each engine still
// lays out with the font. Go Mono is monospaced, so "iiiiiiii" is as wide
// as "mmmmmmmm" only in it.
func TestDWriteRegisterKeepsFontDataInPlace(t *testing.T) {
	const family = "MyGo Test Owned Mono"
	data := slices.Clone(gomono.TTF) // on the heap, which register pins
	monospaced := func(s *System) bool {
		width := func(text string) float32 {
			return s.Layout(Params{Text: text, Style: Style{Size: 20, Family: family}}).Lines[0].Width
		}
		i, m := width("iiiiiiii"), width("mmmmmmmm")
		return i > m-0.5 && i < m+0.5
	}
	var systems []*System
	for i := range 3 {
		s := newSystem()
		if i == 0 {
			s.mu.Lock()
			added := s.engine().(*dwrite).factory5 != 0
			s.mu.Unlock()
			if !added {
				t.Skip("no IDWriteFactory5 (Windows 10 version 1703)")
			}
		}
		before := fontData.owner.refs.Load()
		if err := s.RegisterFont(data, family); err != nil {
			t.Fatal(err)
		}
		if got := fontData.owner.refs.Load(); got <= before {
			t.Errorf("engine %d: DirectWrite holds the owner of the font's data %d times, as before registering it: it copied the data", i+1, got)
		}
		if !monospaced(s) {
			t.Errorf("engine %d: text does not use the registered font", i+1)
		}
		systems = append(systems, s)
	}
	fontData.mu.Lock()
	pinned := fontData.pinned[&data[0]]
	fontData.mu.Unlock()
	if !pinned {
		t.Error("the font's data is not pinned")
	}
	runtime.KeepAlive(systems)
}

// An emoji presentation sequence draws in color even when the text's font
// has its character: Segoe UI has digits and ©, and DirectWrite's fallback
// left 1️⃣ and ©️ in it, a monochrome boxed digit crowding the next
// character. A keycap without U+FE0F, and © alone, stay text.
func TestDWriteEmojiPresentationSequencesDrawInColor(t *testing.T) {
	s := newSystem()
	s.mu.Lock()
	has := s.engine().(*dwrite).hasSystem("Segoe UI Emoji")
	s.mu.Unlock()
	if !has {
		t.Skip("no Segoe UI Emoji")
	}
	first := func(text string) Glyph {
		return s.Layout(Params{Text: text, Style: Style{Size: 20, Family: "system-ui, Microsoft YaHei UI"}}).Lines[0].Glyphs[0]
	}
	for _, text := range []string{"1\uFE0F\u20E3例", "#\uFE0F\u20E3例", "\u00A9\uFE0F例", "\u2764\uFE0F\u200D\U0001F525例"} {
		if g := first(text); !g.Font.color {
			t.Errorf("%+q: first glyph (%d runes) draws in monochrome, want the color emoji", text, g.Runes)
		}
	}
	for _, text := range []string{"1\u20E3例", "\u00A9例", "1例"} {
		if g := first(text); g.Font.color {
			t.Errorf("%+q: first glyph draws in color, want text", text)
		}
	}
}
