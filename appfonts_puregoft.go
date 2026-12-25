//go:build linux || darwin || windows

package glyph

import (
	"bytes"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/go-text/typesetting/font"
	ot "github.com/go-text/typesetting/font/opentype"
)

// OnMissingGlyph, when set, is called for a grapheme cluster that no font can
// draw, during layout. Set it before the first layout.
var OnMissingGlyph func(cluster string)

// appFonts are the fonts of SetAppFonts, by the paths that stand for them.
var (
	appFonts     = map[string][]byte{}
	appFontPaths []string
)

// SetAppFonts makes the fonts of an application, which it has in memory (TTF or
// OTF), the ones that all Contexts draw with. Those of the system are there for
// what they lack alone, so that text looks and measures the same everywhere. The
// first font is also used for a family that is not found, and the first one with
// a fixed width for a monospaced one.
//
// The system's fonts are read in the background: no Context waits for them, but
// the first text that needs one. Call it before the first NewContext. The bytes
// are kept, not copied.
func SetAppFonts(fonts ...[]byte) {
	appFontPaths = nil
	for i, data := range fonts {
		// Not absolute, as the paths of the system's fonts are.
		path := "app:" + strconv.Itoa(i) + ".ttf"
		appFonts[path] = data
		appFontPaths = append(appFontPaths, path)
	}
}

// fontFile is an open font file, or one of SetAppFonts.
type fontFile interface {
	ot.Resource
	io.Closer
}

type memoryFont struct{ *bytes.Reader }

func (memoryFont) Close() error { return nil }

func openFontFile(path string) (fontFile, error) {
	if data, ok := appFonts[path]; ok {
		return memoryFont{bytes.NewReader(data)}, nil
	}
	return os.Open(path)
}

func fontFileSize(f fontFile) int64 {
	switch f := f.(type) {
	case memoryFont:
		return f.Size()
	case *os.File:
		if st, err := f.Stat(); err == nil {
			return st.Size()
		}
	}
	return 0
}

// discoverAppFonts fills the Context from SetAppFonts, and from the system's
// fonts if they have been read already.
func (ctx *Context) discoverAppFonts() {
	ctx.fontPaths = map[string]string{}
	ctx.fontWeights = map[string]font.Weight{}
	ctx.fontItalics = map[string]bool{}
	ctx.families = map[string]string{}
	s := newFontScan(ctx)
	for _, path := range appFontPaths {
		for _, fc := range describeFontFaces(path) {
			alias := "sans-serif"
			if looksMonospace(fc.desc.Family) {
				alias = "monospace"
			}
			if _, ok := ctx.fontPaths[alias]; !ok {
				ctx.fontPaths[alias] = path
			}
			s.considerFace(fc, nil)
		}
	}
	ctx.fallbackPaths = assembleFallbacks(s.colorPaths, s.emojiPaths, s.cjkPaths, s.scriptPaths, s.generalPaths)
	ctx.colorPaths = s.colorPaths
	ctx.fallbackBase = ctx.fontPaths["sans-serif"]
	ctx.systemPending = true
	if systemFontsRead.Load() {
		ctx.addSystemFonts()
		return
	}
	go func() { warmFallbackCoverageOnce(cachedSystemFonts().fallbacks("")) }()
}

// addSystemFonts puts the system's fonts behind those of the application, and
// waits until they have been read. It reports whether there was anything to do.
func (ctx *Context) addSystemFonts() bool {
	if !ctx.systemPending {
		return false
	}
	ctx.systemPending = false
	sf := cachedSystemFonts()
	ctx.fallbackPaths = append(slices.Clip(ctx.fallbackPaths), sf.fallbacks(ctx.lang)...)
	ctx.colorPaths = append(slices.Clip(ctx.colorPaths), sf.color...)
	setFTScriptFallbacks(ctx.fallbackPaths, ctx.fallbackBase)
	setFTColorFallbacks(ctx.colorPaths)
	return true
}

// resolveFallback finds the font for a cluster that the base font does not
// cover, or that is an emoji: with a color font first, then with any.
func (ctx *Context) resolveFallback(text string, wantColor, covered bool,
	ensureFont func(string) ftFont) fbResolution {

	path, isColor := ctx.probeFallback(text, wantColor, ensureFont)
	drawn := strings.ContainsFunc(text, func(r rune) bool { return !unicode.IsControl(r) })
	if path == "" && drawn && ctx.addSystemFonts() {
		path, isColor = ctx.probeFallback(text, wantColor, ensureFont)
	}
	if path == "" && wantColor && !covered {
		path, isColor = ctx.probeFallback(text, false, ensureFont)
	}
	res := fbResolution{path: path, isColor: isColor}
	if path != "" || !covered {
		ctx.cacheFallback(text, res)
	}
	if path == "" && !covered && drawn && OnMissingGlyph != nil {
		OnMissingGlyph(text)
	}
	return res
}
