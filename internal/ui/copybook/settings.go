package copybook

// Settings page copy: the header and its actions, group and row titles with their
// descriptions, the segmented choice labels and the save status. Controller
// errors and notices arrive already phrased and are shown literally;
// only the page's framing has keys here.
const (
	SettingsTitle   Key = "Settings"
	SettingsSave    Key = "Save"
	SettingsDiscard Key = "Discard changes"
	// SettingsApplied follows a successful Save. It says applied, not saved: the controller
	// takes the settings in memory at once and writes them to disk later, and a failed write
	// arrives as its own notice.
	SettingsApplied Key = "Applied"

	// Claude group.
	SettingsGroupClaude      Key = "Claude"
	SettingsModel            Key = "Model"
	SettingsModelHint        Key = "A Claude Code model name, like claude-sonnet-4-5. Leave empty for the default."
	SettingsModelPlaceholder Key = "Default"
	SettingsEffort           Key = "Effort"
	SettingsEffortHint       Key = "How long Claude thinks before acting."
	SettingsEffortDefault    Key = "Default"
	SettingsEffortLow        Key = "Low"
	SettingsEffortMedium     Key = "Medium"
	SettingsEffortHigh       Key = "High"
	SettingsEffortXHigh      Key = "X-high"
	SettingsEffortMax        Key = "Max"

	// Approvals group: when fazai asks before acting, and whether it may act unwatched.
	SettingsGroupApprovals   Key = "Approvals"
	SettingsApprovals        Key = "Ask before"
	SettingsApprovalsHint    Key = "Commands always ask first."
	SettingsApproveImportant Key = "Important steps"
	SettingsApproveEvery     Key = "Every change"
	SettingsApproveCommands  Key = "Commands only"
	SettingsTakeover         Key = "Require takeover detection"
	SettingsTakeoverHint     Key = "Act only while fazai can tell when you touch the mouse or keyboard."

	// Dictation group: what Hex is told and how long a conversation stays open.
	SettingsGroupDictation      Key = "Dictation"
	SettingsLanguage            Key = "Language hint"
	SettingsLanguageHint        Key = "Passed to Hex, like pt-BR. Leave empty to use Hex's setting."
	SettingsLanguagePlaceholder Key = "Hex's setting"
	SettingsFollowUp            Key = "Follow-up window"
	SettingsFollowUpHint        Key = "Requests within this time continue the same conversation, like 3m or 90s."

	// Screen group.
	SettingsGroupScreen Key = "Screen"
	SettingsOverlay     Key = "Show markers and annotations"
	SettingsOverlayHint Key = "Mark where fazai is about to click or type, and draw the circles, arrows and labels it adds."
	SettingsHUDEdge     Key = "HUD position"
	SettingsHUDEdgeHint Key = "The edge of the screen the HUD appears on."
	SettingsEdgeTop     Key = "Top"
	SettingsEdgeBottom  Key = "Bottom"

	// The Setup entry: Hex, startup and key bindings live on the Setup page.
	SettingsSetupLink     Key = "Hex, start at login and shortcuts"
	SettingsSetupLinkHint Key = "Check them on the Setup page."

	// SettingsDismiss closes the notice strip; the notice text itself is the backend's.
	SettingsDismiss Key = "Dismiss"

	// SettingsSelectedMark marks the chosen segment of a choice. It is decorative: the
	// button's pressed state carries the choice for assistive technology.
	SettingsSelectedMark Key = "✓"

	// settingsSaveFailed leads a controller error, which follows as its own sentence.
	settingsSaveFailed = "Couldn't save your settings."
)

// SettingsSaveFailed says the controller refused a save; reason is its error text, shown
// literally after our sentence.
func SettingsSaveFailed(reason string) string {
	if reason == "" {
		return settingsSaveFailed
	}
	return settingsSaveFailed + " " + reason
}

// SettingsAbout is the accessible description of a control: its row title and the row's
// description, read after the control's own label.
func SettingsAbout(title, hint Key) string {
	return Text(title) + ". " + Text(hint)
}
