package api

// inlineContentType selects a type from parsed details, never a filename or MIME
// sniff. An empty result requires attachment disposition. HTML, SVG and XML are
// excluded because content is served on the hub's authenticated origin.
func inlineContentType(kind, format string) string {
	switch kind {
	case "image":
		switch format {
		case "png":
			return "image/png"
		case "jpeg":
			return "image/jpeg"
		case "gif":
			return "image/gif"
		case "webp":
			return "image/webp"
		case "avif":
			return "image/avif"
		}
	case "audio":
		switch format {
		case "mp3":
			return "audio/mpeg"
		case "mp4", "m4a":
			return "audio/mp4"
		case "webm":
			return "audio/webm"
		case "flac":
			return "audio/flac"
		case "ogg":
			return "audio/ogg"
		case "wav":
			return "audio/wav"
		case "aac":
			return "audio/aac"
		}
	case "video":
		switch format {
		case "mp4":
			return "video/mp4"
		case "mov":
			return "video/quicktime"
		case "webm":
			return "video/webm"
		case "mkv":
			return "video/x-matroska"
		case "ogg":
			return "video/ogg"
		}
	}
	// Caller validation: only explicitly allowlisted kind/format pairs can inline.
	return ""
}
