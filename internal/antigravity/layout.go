package antigravity

import "path/filepath"

const transcriptFileName = "transcript_full.jsonl"

func IsTranscriptFile(sourcePath string) bool {
	return filepath.Base(sourcePath) == transcriptFileName && ConversationIDFromPath(sourcePath) != ""
}

func IsMirrorDir(name string) bool {
	switch name {
	case "chunks", "steps", "scratch", ".user_uploaded", "messages":
		return true
	default:
		return false
	}
}
