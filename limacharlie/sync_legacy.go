package limacharlie

import (
	"fmt"
	"sort"
	"strings"
)

// The legacy services ("replicants") were retired in favor of extensions.
// Sync cannot apply anything for them any more, so a config that still
// carries one fails with an error that names the replacement instead of
// being silently ignored.

// LegacyServicesRetiredError is returned by SyncFetch and SyncPush when
// asked to handle a retired legacy service.
type LegacyServicesRetiredError struct {
	// What lists the offending parts of the request, such as
	// `resources: replicant` or `integrity`.
	What []string
}

func (e *LegacyServicesRetiredError) Error() string {
	return fmt.Sprintf(
		"legacy services were retired and can no longer be synced (%s); use extensions instead (https://docs.limacharlie.io/docs/extensions): "+
			"integrity -> ext-integrity, exfil -> ext-exfil, artifact (logging) -> ext-artifact, yara -> ext-yara, "+
			"and subscribe to extensions with the `extensions` section instead of `resources: replicant`/`service`",
		strings.Join(e.What, ", "))
}

// legacyServiceFetchOptions names the retired services a fetch asks for.
func legacyServiceFetchOptions(options SyncOptions) []string {
	var what []string
	if options.SyncIntegrity {
		what = append(what, "sync_integrity")
	}
	if options.SyncExfil {
		what = append(what, "sync_exfil")
	}
	if options.SyncArtifacts {
		what = append(what, "sync_artifacts")
	}
	if options.SyncYara {
		what = append(what, "sync_yara")
	}
	return what
}

// legacyServiceConfig names the retired services a config still carries:
// sections for the retired rule services, and `replicant` or `service`
// resource categories (the key being present is enough, even when empty,
// since a forced push would otherwise try to unsubscribe from them).
func legacyServiceConfig(conf OrgConfig) []string {
	var what []string
	for name, section := range map[string]orgSyncLegacySection{
		"integrity": conf.Integrity,
		"exfil":     conf.Exfil,
		"artifact":  conf.Artifacts,
		"yara":      conf.Yara,
	} {
		if len(section) != 0 {
			what = append(what, name)
		}
	}
	for _, cat := range []string{ResourceCategories.Replicant, ResourceCategories.Service} {
		if _, ok := conf.Resources[cat]; ok {
			what = append(what, "resources: "+cat)
		}
	}
	sort.Strings(what)
	return what
}

func rejectLegacyServices(what []string) error {
	if len(what) == 0 {
		return nil
	}
	return &LegacyServicesRetiredError{What: what}
}
