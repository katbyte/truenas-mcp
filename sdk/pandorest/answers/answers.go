// Package answers says what TrueNAS's answers are made of where their shape alone cannot. The import types the answers the description leaves
// untyped from what the live suite heard (api-defs/truenas-answers-<release>.json), and the suite notes them by these rules.
package answers

import "github.com/katbyte/pandorest/shapes"

// Rules are TrueNAS's.
var Rules = shapes.Rules{
	// a choice is offered by its value: a disk by its path, a device by its address, a shell by where it is installed; and an SMB preset by its name
	KeyedEnds: map[string][]string{"": {"_choices"}},
	Keyed:     []string{"sharing.smb.presets"},
	// a dataset, and each of its children, is a record though it has more fields than a list kept by name usually has
	FieldEnds: map[string][]string{"pool.dataset.details": {"[]"}},
	// the API's own description; and what a device is depends on the kind asked for, an app's settings on the app, a job's answer on the job, a
	// file's permissions on the kind of list they are kept in, and a disk's temperature on whether its limit is asked for too
	AnythingEnds: map[string][]string{"core.get_methods": {""}, "device.get_info": {""}, "app.config": {""}, "core.job_wait": {""}, "filesystem.getacl": {""}, "disk.temperatures": {""}},
}

// File is where what the live suite heard is kept, for a release, under the repository's root.
func File(root, release string) string {
	return root + "/api-defs/truenas-answers-" + release + ".json"
}
