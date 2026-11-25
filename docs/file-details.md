# File details

## Previews in the hub

File tabs show the image, player or archive listing beside the available details. Audio and video
playback depends on the browser's codec support. Unsupported image formats and codecs keep their
details and Download action. Archive listings are read-only, and empty archives show an explicit
empty state. Failed previews offer Retry.

PDFs render with pdf.js in the hub: every page stacked at the pane's width with selectable text,
drawn as it scrolls into view, and the page count in the header. pdf.js reads the file in HTTP
ranges through a media link, so PDFs of any size open without the whole-file preview cap. PDF
JavaScript does not run, links inside a PDF are not followed, and password-protected PDFs are not
opened.

Images are downloaded in full only below the whole-file preview cap. File tabs also respect the
node's 32 MiB whole-read limit. Audio and video stream through short-lived media links rather than
downloading the whole file first.

Every file view has one header bar: the file's path, its state (`saving`), the Preview, Source and
Changes switch for text in a file tab, and Download. Files download through an attachment link,
including node files above 32 MiB.

## Computing details

Node-file details are computed on request and are not cached on the node.

The read-only MCP tool `get_node_file_details` defaults to Allow. It accepts a root, path and topic.

## Whole-file preview cap

The instance-wide whole-file cap defaults to **32 MiB**, with an allowed range of **1 MiB to 512
MiB**. Clearing the configured value restores the default. The `set_preview_cap` and
`clear_preview_cap` MCP tools default to Blocked. Node details requests use the hub's effective
setting.

In Settings, change **Preview cap (MiB)** under **Whole-file preview cap**. Valid changes save
automatically; clearing the override restores 32 MiB.

Details are computed on each request, so a raised cap applies to the next request for a file that
exceeded the previous cap. The node's separate 32 MiB limit for whole-file content reads is
unchanged.

## Supported metadata

The server's file-details parser identifies content from its bytes, not its filename. Metadata
availability depends on what the file records; a missing field is not a zero measurement. Metadata
support does not mean the browser can display an image or play a codec.

| Formats                              | Details                                                                                             |
| ------------------------------------ | --------------------------------------------------------------------------------------------------- |
| PNG, JPEG, GIF, WebP, BMP, TIFF, SVG | Dimensions, color model and bit depth where recorded; JPEG and TIFF EXIF                            |
| AVIF, HEIC                           | Dimensions and bit depth; HEIC EXIF                                                                 |
| MP4, MOV, M4A                        | Streams, codecs, duration, bitrate, sample rate, channels, resolution and frame rate where recorded |
| WebM, MKV                            | Streams, codecs, duration, resolution, frame rate and audio parameters where recorded               |
| MP3, FLAC, Ogg Vorbis/Opus, WAV, AAC | Codec, duration, bitrate and audio parameters                                                       |
| ZIP, tar, tar.gz, 7z, RAR            | Entry names, sizes, compressed sizes where available, modification times, permissions and totals    |
| PDF                                  | PDF version from the header                                                                         |

Archive entries are listed without extraction. ZIP, 7z and RAR metadata can be read without
downloading entry contents. Plain tar skips file payloads by seeking. Compressed tar must be
decompressed to list entries, so its stored size is subject to the whole-file preview cap, as are
images. Media metadata is not subject to that cap.

7z encoded headers support Copy, LZMA and LZMA2. External metadata streams and other encoded-header
coders return a parsing error. Unsupported formats return no format-specific details; malformed
supported files return a parsing error rather than partial facts.

## Media links

Authenticated operators can create a temporary read-only file link with `POST /api/media-links`.
Agents cannot mint these links through MCP. The response contains `url`, a hub-relative `/media/...`
address, and `expiresAt`. Resolve the address against the hub URL, not the app's origin. A player or
download can fetch it without a login cookie or authorization header.

Send `nodeId`, `root`, `path`, `topic` and `disposition` (`inline` or `attachment`). A link grants
only that file: query parameters on the media URL cannot select another path.

Links expire after five minutes, end when their original login session ends, and stop working when
hubd restarts. Treat the entire URL as a credential: do not share or log it. Request a new link
after expiry.

The server selects content types from parsed details, not filenames. Only allowlisted audio, video
and raster images can be inline; HTML, SVG, XML and unsupported formats are attachments. Media URLs
support byte ranges. Whole node downloads can exceed the ordinary 32 MiB file-read limit; if a file
changes during an assembled download, the response is cut short rather than mixing versions. A
sandbox that reports no modification time can serve a single ranged chunk, but a whole download
fails with "Download failed: the sandbox did not report the file's modification time".
