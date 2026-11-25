package protocol

import "time"

// NodeFileDetails includes the size needed to choose a preview before fetching content.
type NodeFileDetails struct {
	Size    int64       `json:"size"`
	Details FileDetails `json:"details"`
}

type FileKind string

const (
	FileKindOther    FileKind = "other"
	FileKindImage    FileKind = "image"
	FileKindAudio    FileKind = "audio"
	FileKindVideo    FileKind = "video"
	FileKindArchive  FileKind = "archive"
	FileKindDocument FileKind = "document"
)

type FileDetailsStatus string

const (
	FileDetailsReady   FileDetailsStatus = "ready"
	FileDetailsOverCap FileDetailsStatus = "over_cap"
)

// FileDetails describes detected content, not the file extension. Only the payload
// named by Kind is populated. Over-cap results record the cap used for recomputation.
// Durations are seconds, bitrates bits/second, sample rates Hz and sizes bytes.
type FileDetails struct {
	Kind     FileKind             `json:"kind"`
	Status   FileDetailsStatus    `json:"status"`
	Format   string               `json:"format,omitempty"`
	MIMEType string               `json:"mimeType,omitempty"`
	CapBytes int64                `json:"capBytes,omitempty"`
	Image    *FileImageDetails    `json:"image,omitempty"`
	Media    *FileMediaDetails    `json:"media,omitempty"`
	Archive  *FileArchiveDetails  `json:"archive,omitempty"`
	Document *FileDocumentDetails `json:"document,omitempty"`
}

type FileImageDetails struct {
	Width      int       `json:"width"`
	Height     int       `json:"height"`
	ColorModel string    `json:"colorModel,omitempty"`
	BitDepth   int       `json:"bitDepth,omitempty"` // bits per color sample, not per pixel
	EXIF       *FileEXIF `json:"exif,omitempty"`
}

// FileEXIF contains common photographic tags. Coordinates are signed degrees;
// ExposureTime is seconds, FNumber is the aperture ratio, FocalLength is mm.
type FileEXIF struct {
	Make         string   `json:"make,omitempty"`
	Model        string   `json:"model,omitempty"`
	LensModel    string   `json:"lensModel,omitempty"`
	Software     string   `json:"software,omitempty"`
	DateTime     string   `json:"dateTime,omitempty"`
	Orientation  int      `json:"orientation,omitempty"`
	ExposureTime float64  `json:"exposureTime,omitempty"`
	FNumber      float64  `json:"fNumber,omitempty"`
	ISO          int      `json:"iso,omitempty"`
	FocalLength  float64  `json:"focalLength,omitempty"`
	Latitude     *float64 `json:"latitude,omitempty"`
	Longitude    *float64 `json:"longitude,omitempty"`
}

type FileMediaDetails struct {
	Duration float64           `json:"duration,omitempty"`
	BitRate  int64             `json:"bitRate,omitempty"`
	Streams  []FileMediaStream `json:"streams"`
}

type FileMediaStream struct {
	Kind       FileKind `json:"kind"` // audio or video
	Codec      string   `json:"codec"`
	Duration   float64  `json:"duration,omitempty"`
	BitRate    int64    `json:"bitRate,omitempty"`
	SampleRate int      `json:"sampleRate,omitempty"`
	Channels   int      `json:"channels,omitempty"`
	BitDepth   int      `json:"bitDepth,omitempty"`
	Width      int      `json:"width,omitempty"`
	Height     int      `json:"height,omitempty"`
	FrameRate  float64  `json:"frameRate,omitempty"`
}

// FileDocumentDetails holds the version from a document's header, such as "1.7" for a PDF.
type FileDocumentDetails struct {
	Version string `json:"version,omitempty"`
}

type FileArchiveDetails struct {
	Entries        []FileArchiveEntry `json:"entries"`
	TotalSize      int64              `json:"totalSize"`
	CompressedSize *int64             `json:"compressedSize,omitempty"`
}

type FileArchiveEntry struct {
	Name           string     `json:"name"`
	Size           int64      `json:"size"`
	CompressedSize *int64     `json:"compressedSize,omitempty"`
	ModifiedAt     *time.Time `json:"modifiedAt,omitempty"`
	Mode           string     `json:"mode,omitempty"`
	Directory      bool       `json:"directory"`
}
