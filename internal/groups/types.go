package groups

// Participant is one group member.
type Participant struct {
	JID   string
	Admin string // "" = member, "admin" / "superadmin" = admin ranks (whatsmeow shapes)
}
