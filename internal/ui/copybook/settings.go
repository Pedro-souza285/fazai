package copybook

import "fmt"

// Settings page copy: the header and its actions, the agent and model group, the segmented
// choice labels and the save status. Controller errors and notices arrive already phrased
// and are shown literally; only the page's framing has keys here.
const (
	SettingsTitle   Key = "Settings"
	SettingsSave    Key = "Save"
	SettingsDiscard Key = "Discard changes"
	// SettingsApplied follows a successful Save. It says applied, not saved: the controller
	// takes the settings in memory at once and writes them to disk later, and a failed write
	// arrives as its own notice.
	SettingsApplied Key = "Applied"

	// Agent group: the agent the user picks, its saved setup check and the bounded model
	// picker. The row has its own name so the group heading is not repeated.
	SettingsGroupAgent Key = "Agent"
	SettingsAgent      Key = "Conversation agent"
	SettingsAgentHint  Key = "The agent that runs the conversation, using your own login."

	SettingsSetupPassed    Key = "Saved agent setup check passed."
	SettingsSetupUnchecked Key = "Saved agent setup check hasn't finished."
	SettingsSetupSavedOnly Key = "This draft isn't the saved agent, so its setup is unchecked."

	SettingsModelsUnchecked     Key = "Vision models haven't been requested."
	SettingsModelsLoading       Key = "Loading vision models…"
	SettingsModelsNone          Key = "No vision models returned."
	SettingsModelsNoMatches     Key = "No vision models match the search."
	SettingsModelHiddenBySearch Key = "The search hides the selected model. It stays selected."
	SettingsModelDefault        Key = "Default model"
	SettingsModelDefaultHint    Key = "Use the default model, marked below."
	SettingsModelAgentDefault   Key = "Default"
	SettingsModelSearch         Key = "Search models"
	SettingsModelSearchHint     Key = "Filter vision models by name or ID."
	SettingsModelsPrevious      Key = "Previous"
	SettingsModelsNext          Key = "Next"
	SettingsModelsPreviousHint  Key = "Show the previous page of models."
	SettingsModelsNextHint      Key = "Show the next page of models."
	SettingsModelsRetry         Key = "Retry"
	SettingsModelsRetryHint     Key = "Ask the agent for its vision models again."

	// Effort choice: supported by Claude Code and Codex.
	SettingsEffort        Key = "Effort"
	SettingsEffortHint    Key = "How long the agent thinks before acting."
	SettingsEffortDefault Key = "Default"
	SettingsEffortLow     Key = "Low"
	SettingsEffortMedium  Key = "Medium"
	SettingsEffortHigh    Key = "High"
	SettingsEffortXHigh   Key = "X-high"
	SettingsEffortMax     Key = "Max"

	// Approvals group: when fazai asks before acting, and whether it may act unwatched.
	SettingsGroupApprovals   Key = "Approvals"
	SettingsApprovals        Key = "Ask before"
	SettingsApprovalsHint    Key = "Shell commands always ask first, except in Yolo."
	SettingsApproveImportant Key = "Important steps"
	SettingsApproveEvery     Key = "Every change"
	SettingsApproveCommands  Key = "Commands only"
	SettingsApproveYolo      Key = "Yolo"
	SettingsYoloWarning      Key = "Yolo runs every action, even shell commands, without asking."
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

	// The native Windows window names itself and its model list, which GTK gets from the
	// app window and from the rows.
	SettingsWindowTitle Key = "fazai settings"
	SettingsModelList   Key = "Vision models"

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

// SettingsModelsFailed says the agent's model list could not be read; reason is the
// backend's literal error after the plain prefix.
func SettingsModelsFailed(reason string) string {
	return "Model list: " + reason
}

// SettingsModelsCount counts returned vision models with a singular form for one.
func SettingsModelsCount(n int) string {
	if n == 1 {
		return "1 vision model returned"
	}
	return fmt.Sprintf("%d vision models returned", n)
}

// SettingsModelsPage is the picker's one-based page position.
func SettingsModelsPage(page, pages int) string {
	return fmt.Sprintf("Page %d of %d", page, pages)
}

// SettingsModelUnavailable explains that a saved or draft model is absent from the agent's
// returned vision models. It stays selectable nowhere else, but remains the draft until the
// user chooses another model.
func SettingsModelUnavailable(id string) string {
	return fmt.Sprintf("The selected model isn't in the returned vision models: %s. It stays selected until you choose another.", id)
}

// SettingsModelLabel is a model row's accessible name: its display name plus the exact ID,
// so models with the same name stay distinct. The CLI-default row has no ID.
func SettingsModelLabel(name, id string) string {
	if id == "" {
		return name
	}
	return name + ", " + id
}

// SettingsModelDefaultMeta marks the model used when none is selected.
func SettingsModelDefaultMeta(id string) string {
	return Text(SettingsModelAgentDefault) + " · " + id
}

// SettingsAbout is the accessible description of a control: its row title and the row's
// description, read after the control's own label.
func SettingsAbout(title, hint Key) string {
	return Text(title) + ". " + Text(hint)
}
