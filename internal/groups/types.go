package groups

// GroupSnapshot is the caller-provided view of a group's metadata (v1
// groupMetadata cache): the moderation guards take it as a plain struct so
// they unit-test without a WhatsApp client.
type GroupSnapshot struct {
	JID          string
	Participants []Participant
}

// Participant is one group member.
type Participant struct {
	JID   string
	Admin string // "" = member, "admin" / "superadmin" = admin ranks (whatsmeow shapes)
}
