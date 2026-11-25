package api

import "testing"

func TestInlineContentType(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ kind, format, want string }{
		{"image", "png", "image/png"},
		{"image", "jpeg", "image/jpeg"},
		{"image", "gif", "image/gif"},
		{"image", "webp", "image/webp"},
		{"image", "avif", "image/avif"},
		{"audio", "mp3", "audio/mpeg"},
		{"audio", "m4a", "audio/mp4"},
		{"audio", "mp4", "audio/mp4"},
		{"audio", "webm", "audio/webm"},
		{"audio", "flac", "audio/flac"},
		{"audio", "ogg", "audio/ogg"},
		{"audio", "wav", "audio/wav"},
		{"audio", "aac", "audio/aac"},
		{"video", "mp4", "video/mp4"},
		{"video", "mov", "video/quicktime"},
		{"video", "webm", "video/webm"},
		{"video", "mkv", "video/x-matroska"},
		{"video", "ogg", "video/ogg"},
		{"", "", ""},
		{"image", "svg", ""},
		{"other", "html", ""},
		{"image", "html", ""},
		{"image", "xml", ""},
		{"image", "bmp", ""},
		{"image", "tiff", ""},
		{"image", "heic", ""},
		{"other", "png", ""},
		{"archive", "zip", ""},
		{"video", "html", ""},
	} {
		t.Run(tt.kind+"/"+tt.format, func(t *testing.T) {
			if got := inlineContentType(tt.kind, tt.format); got != tt.want {
				t.Fatalf("inlineContentType(%q, %q) = %q, want %q", tt.kind, tt.format, got, tt.want)
			}
		})
	}
}
