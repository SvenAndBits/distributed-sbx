---
default: patch
---

### Restart with a large or damaged guest configuration

- Preparation and Restart no longer fail with "Argument list too long" once `~/.claude.json` or another seeded guest document grows past 128 KiB. The node sends the document on standard input and replaces the file atomically, at mode 0600; a symbolic link keeps pointing at the file it names. The replacement is a new file owned by the sandbox user, so hard links to the old file are not updated. A seed whose target is a directory fails with "is a directory", and temporary files an interrupted write left behind are removed.
- An empty `~/.claude/settings.json`, `~/.claude.json`, `~/.docker/config.json` or OAuth credential file, as an unclean VM stop can leave, is seeded again. A non-empty file that is not valid JSON is moved to a `.malformed-<UTC time>` file beside it, a new one is written, and the topic shows a notice naming the moved file. Both used to stop Restart until Destroy & recreate.
- File view modification times are read for directories with many long file names.
