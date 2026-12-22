package health

// platformTakeover has no advice to give yet: fazai can't watch the keyboard and mouse on macOS,
// so the check always fails and no setting would change that.
var platformTakeover = takeoverHints{
	permission:        func(error, string) bool { return false },
	permissionSummary: "Can't watch the keyboard and mouse",
	permissionFix:     "",
	otherFix:          func(error, string) string { return "" },
}
