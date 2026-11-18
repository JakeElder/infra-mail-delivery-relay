package webhook

var knownApps = map[string]bool{"2pm-web": true, "chaisot-web": true}
var knownMessageKinds = map[string]bool{"verification": true}

func correlationDimensions(tag *CorrelationTag) (string, string) {
	app, messageKind := "unknown", "unknown"
	if tag == nil {
		return app, messageKind
	}
	if knownApps[tag.Origin] {
		app = tag.Origin
	}
	if knownMessageKinds[tag.Kind] {
		messageKind = tag.Kind
	}
	return app, messageKind
}
