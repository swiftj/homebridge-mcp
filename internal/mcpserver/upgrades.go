package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"io"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/swiftj/homebridge-mcp/internal/aptpkg"
	"github.com/swiftj/homebridge-mcp/internal/nodedist"
	"github.com/swiftj/homebridge-mcp/internal/npm"
	"github.com/swiftj/homebridge-mcp/internal/semver"
)

// Homebridge and Node.js changes (docs/services.md, Upgrade preflight and
// rollback): how this host's Homebridge was installed, the preflight of a
// Homebridge or Node.js change, and how each is made.

// NodeSource is the Node.js release data. *nodedist.Client implements it.
type NodeSource interface {
	Releases(ctx context.Context) ([]nodedist.Release, error)
	Schedule(ctx context.Context) (map[int]nodedist.Line, error)
}

// AptSource is the apt package releases. *aptpkg.Client implements it.
type AptSource interface {
	Releases(ctx context.Context) ([]aptpkg.Release, error)
}

// HostOps runs privileged host operations. *hostops.Ops implements it.
type HostOps interface {
	AptInstall(ctx context.Context, version string, out io.Writer) error
	AptSnapshot(ctx context.Context, out io.Writer) (string, error)
	AptRestore(ctx context.Context, id string, out io.Writer) error
	UpdateNode(ctx context.Context, version string, out io.Writer) error
	Rebuild(ctx context.Context, name string, out io.Writer) error
	ServiceRestart(ctx context.Context, out io.Writer) error
	AptInstalledVersion(ctx context.Context) (string, error)
}

var (
	_ NodeSource = (*nodedist.Client)(nil)
	_ AptSource  = (*aptpkg.Client)(nil)
)

// Install kinds.
const (
	installApt       = "apt"
	installHBService = "hb-service"
	installDocker    = "docker"
	installSynology  = "synology"
	installOther     = "other"
)

// Ways a change is made.
const (
	methodApt       = "apt"        // the homebridge apt package, through the helper
	methodUI        = "ui"         // the Homebridge UI's own Homebridge update
	methodHBService = "hb-service" // hb-service update-node, through the helper
)

// nodeFloor is the lowest Node.js version hb-service installs.
const nodeFloor = "22.12.0"

// installInfo is how Homebridge is installed on this host.
type installInfo struct {
	Kind string `json:"kind"`
	// NodeVersion is the running Node.js, without "v".
	NodeVersion string `json:"nodeVersion"`
	// NodePath is the directory of the node binary.
	NodePath string `json:"nodePath,omitempty"`
	// Homebridge is the running Homebridge version.
	Homebridge string `json:"homebridgeVersion,omitempty"`
	// AptVersion is the installed apt package version (apt only).
	AptVersion string `json:"aptPackageVersion,omitempty"`
	// HomebridgeMethod and NodeMethod are how each can be changed here;
	// "" when it cannot, with the reason.
	HomebridgeMethod string `json:"homebridgeMethod,omitempty"`
	HomebridgeReason string `json:"homebridgeUnsupportedReason,omitempty"`
	NodeMethod       string `json:"nodeMethod,omitempty"`
	NodeReason       string `json:"nodeUnsupportedReason,omitempty"`
}

var installInfoSchema = objectSchema(map[string]any{
	"kind":                        map[string]any{"type": "string", "enum": []any{installApt, installHBService, installDocker, installSynology, installOther}},
	"nodeVersion":                 stringSchema,
	"nodePath":                    stringSchema,
	"homebridgeVersion":           stringSchema,
	"aptPackageVersion":           stringSchema,
	"homebridgeMethod":            stringSchema,
	"homebridgeUnsupportedReason": stringSchema,
	"nodeMethod":                  stringSchema,
	"nodeUnsupportedReason":       stringSchema,
})

const noHostOps = "host operations are off: this needs the privileged helper (-helper) and the Homebridge UI on this host"

// hbServiceNodeDirs are the node directories hb-service update-node
// changes.
func hbServiceNodeDirs(goos string) []string {
	if goos == "darwin" {
		return []string{"/usr/local/bin"}
	}
	return []string{"/usr/bin", "/usr/local/bin", "/opt/homebridge/bin"}
}

// detectInstall works out how Homebridge is installed and how each kind of
// change can be made here.
func (r *registry) detectInstall(ctx context.Context, hb Homebridge) (installInfo, error) {
	info, err := hb.ServerInformation(ctx)
	if err != nil {
		return installInfo{}, fmt.Errorf("reading the server information: %w", uiAdminError(err))
	}
	var out installInfo
	nodeVersion, _ := info["nodeVersion"].(string)
	out.NodeVersion = strings.TrimPrefix(nodeVersion, "v")
	out.Homebridge = currentVersions(ctx, hb).homebridge
	if nj, err := hb.NodeJS(ctx); err == nil {
		out.NodePath = nj.InstallPath
	}
	flag := func(k string) bool { b, _ := info[k].(bool); return b }
	host := r.opts.Host
	switch {
	case flag("homebridgeRunningInPackageMode"):
		out.Kind = installApt
		if host != nil {
			out.AptVersion, _ = host.AptInstalledVersion(ctx)
		}
	case flag("homebridgeRunningInDocker"):
		out.Kind = installDocker
	case flag("homebridgeRunningInSynologyPackage"):
		out.Kind = installSynology
	case slices.Contains(hbServiceNodeDirs(runtime.GOOS), out.NodePath):
		out.Kind = installHBService
	default:
		out.Kind = installOther
	}

	switch out.Kind {
	case installApt:
		switch {
		case host == nil:
			out.HomebridgeReason, out.NodeReason = noHostOps, noHostOps
		case r.opts.Apt == nil:
			out.HomebridgeReason, out.NodeReason = "the apt release data is not available", "the apt release data is not available"
		default:
			out.HomebridgeMethod, out.NodeMethod = methodApt, methodApt
		}
	case installSynology:
		out.HomebridgeMethod = methodUI
		out.NodeReason = "on Synology DSM, Node.js comes from Synology's Node.js package; update it in Package Center"
	case installDocker:
		out.HomebridgeMethod = methodUI
		out.NodeReason = "in Docker, Node.js comes with the image; pull a newer image instead"
	case installHBService:
		out.HomebridgeMethod = methodUI
		if host == nil {
			out.NodeReason = noHostOps
		} else {
			out.NodeMethod = methodHBService
		}
	default:
		out.HomebridgeMethod = methodUI
		out.NodeReason = fmt.Sprintf("Node.js in %q is not an installation hb-service can change (it handles %s)", out.NodePath, strings.Join(hbServiceNodeDirs(runtime.GOOS), ", "))
		if out.NodePath == "" {
			out.NodeReason = "the Homebridge UI did not say where Node.js is installed"
		}
	}
	return out, nil
}

// ── Preflight ───────────────────────────────────────────────────────

// incompatiblePlugin is an installed plugin that does not support the
// target versions.
type incompatiblePlugin struct {
	Name      string `json:"name"`
	Installed string `json:"installed"`
	// Requires says which engines range fails.
	Requires string `json:"requires"`
	// NewestCompatible is the newest published version that supports the
	// targets, "" when none does.
	NewestCompatible string `json:"newestCompatible,omitempty"`
}

// packageChange is the apt package change of an apt upgrade.
type packageChange struct {
	From string `json:"from"`
	To   string `json:"to"`
	// Ships is what the target package brings.
	Node       string `json:"node"`
	Homebridge string `json:"homebridge"`
	UI         string `json:"ui"`
	// Rollback says how the change would be rolled back.
	Rollback string `json:"rollback"`
}

// upgradePreflight is the preflight of a Homebridge or Node.js change.
type upgradePreflight struct {
	preflightResult
	Method              string               `json:"method"`
	NodeFrom            string               `json:"nodeFrom,omitempty"`
	NodeTo              string               `json:"nodeTo,omitempty"`
	HomebridgeFrom      string               `json:"homebridgeFrom,omitempty"`
	HomebridgeTo        string               `json:"homebridgeTo,omitempty"`
	Package             *packageChange       `json:"package,omitempty"`
	Rebuild             bool                 `json:"rebuild"`
	IncompatiblePlugins []incompatiblePlugin `json:"incompatiblePlugins"`
	// AptReleases lists which package versions bring which versions
	// (newest first, at most 10), for Node.js on the apt install.
	AptReleases []aptpkg.Release `json:"aptReleases,omitempty"`
}

var upgradePreflightSchema = func() map[string]any {
	props := map[string]any{}
	for k, v := range preflightSchema["properties"].(map[string]any) {
		props[k] = v
	}
	props["method"] = stringSchema
	props["nodeFrom"] = stringSchema
	props["nodeTo"] = stringSchema
	props["homebridgeFrom"] = stringSchema
	props["homebridgeTo"] = stringSchema
	props["package"] = objectSchema(map[string]any{
		"from": stringSchema, "to": stringSchema, "node": stringSchema, "homebridge": stringSchema, "ui": stringSchema, "rollback": stringSchema,
	})
	props["rebuild"] = map[string]any{"type": "boolean"}
	props["incompatiblePlugins"] = incompatiblePluginsSchema
	props["aptReleases"] = map[string]any{"type": []any{"array", "null"}, "items": objectSchema(map[string]any{
		"version": stringSchema, "published": stringSchema, "node": stringSchema, "homebridge": stringSchema, "ui": stringSchema,
	})}
	return objectSchema(props)
}()

var incompatiblePluginsSchema = map[string]any{"type": []any{"array", "null"}, "items": objectSchema(map[string]any{
	"name": stringSchema, "installed": stringSchema, "requires": stringSchema, "newestCompatible": stringSchema,
})}

// homebridgePackage is the npm name of Homebridge.
const homebridgePackage = "homebridge"

// homebridgeRepo is where Homebridge's changelog is read.
const homebridgeRepo = "https://github.com/homebridge/homebridge"

// upgradeTarget is what a Homebridge or Node.js change moves to.
type upgradeTarget struct {
	hbTo, nodeTo string
	apt          *aptpkg.Release
}

// resolveHomebridgeTarget works out the target of update_homebridge:
// on the apt install, version is a package version ("" is the newest);
// elsewhere a Homebridge version or dist-tag ("" is latest).
func (r *registry) resolveHomebridgeTarget(ctx context.Context, inst installInfo, version string) (upgradeTarget, error) {
	if inst.HomebridgeMethod == "" {
		return upgradeTarget{}, errors.New("Homebridge cannot be updated here: " + inst.HomebridgeReason) //nolint:staticcheck // a name
	}
	if inst.HomebridgeMethod == methodApt {
		rels, err := r.opts.Apt.Releases(ctx)
		if err != nil {
			return upgradeTarget{}, fmt.Errorf("reading the apt package releases: %w", err)
		}
		if len(rels) == 0 {
			return upgradeTarget{}, errors.New("no stable apt package releases were found")
		}
		rel := rels[0]
		if version != "" && version != "latest" {
			var ok bool
			if rel, ok = aptpkg.Find(rels, version); !ok {
				return upgradeTarget{}, fmt.Errorf("no stable homebridge apt package %s; on the apt install, version is the package version (such as %s, which brings Homebridge %s)",
					version, rels[0].Version, rels[0].Homebridge)
			}
		}
		if rel.Version == inst.AptVersion {
			return upgradeTarget{}, fmt.Errorf("the homebridge apt package is already at %s", rel.Version)
		}
		return upgradeTarget{hbTo: rel.Homebridge, nodeTo: rel.Node, apt: &rel}, nil
	}
	if r.opts.NPM == nil {
		return upgradeTarget{}, errors.New("npm is not available in this server")
	}
	p, err := r.opts.NPM.Packument(ctx, homebridgePackage)
	if err != nil {
		return upgradeTarget{}, fmt.Errorf("reading homebridge from npm: %w", err)
	}
	if version == "" {
		version = "latest"
	}
	v, err := p.Resolve(version)
	if err != nil {
		return upgradeTarget{}, err
	}
	if v.Version == inst.Homebridge {
		return upgradeTarget{}, fmt.Errorf("Homebridge is already at %s", v.Version) //nolint:staticcheck // a name
	}
	return upgradeTarget{hbTo: v.Version, nodeTo: inst.NodeVersion}, nil
}

// resolveNodeTarget works out the target of upgrade_node: version is
// "lts" (default), a major ("24"), a minor ("24.3") or an exact version.
func (r *registry) resolveNodeTarget(ctx context.Context, inst installInfo, version string) (upgradeTarget, []aptpkg.Release, error) {
	if inst.NodeMethod == "" {
		return upgradeTarget{}, nil, errors.New("Node.js cannot be changed here: " + inst.NodeReason) //nolint:staticcheck // a name
	}
	if version == "" {
		version = "lts"
	}
	if r.opts.Node == nil {
		return upgradeTarget{}, nil, errors.New("the Node.js release data is not available")
	}
	rels, err := r.opts.Node.Releases(ctx)
	if err != nil {
		return upgradeTarget{}, nil, fmt.Errorf("reading Node.js releases: %w", err)
	}
	want, err := nodedist.Find(rels, version)
	if err != nil {
		return upgradeTarget{}, nil, err
	}
	if inst.NodeMethod == methodHBService {
		to := strings.TrimPrefix(want.Version, "v")
		if to == inst.NodeVersion {
			return upgradeTarget{}, nil, fmt.Errorf("Node.js is already at %s", to) //nolint:staticcheck // a name
		}
		return upgradeTarget{hbTo: inst.Homebridge, nodeTo: to}, nil, nil
	}

	// The apt install: Node.js comes with the package. Find the newest
	// package that brings the wanted line (or exact version).
	apt, err := r.opts.Apt.Releases(ctx)
	if err != nil {
		return upgradeTarget{}, nil, fmt.Errorf("reading the apt package releases: %w", err)
	}
	shown := apt[:min(len(apt), 10)]
	exact := strings.Count(strings.TrimPrefix(strings.TrimSpace(version), "v"), ".") == 2
	for _, rel := range apt {
		match := nodedist.Major(rel.Node) == nodedist.Major(want.Version)
		if exact {
			match = rel.Node == strings.TrimPrefix(want.Version, "v")
		}
		if !match {
			continue
		}
		if rel.Version == inst.AptVersion {
			return upgradeTarget{}, shown, fmt.Errorf("the installed homebridge apt package %s already brings Node.js %s; no newer package brings the %s line", rel.Version, rel.Node, version)
		}
		rel := rel
		return upgradeTarget{hbTo: rel.Homebridge, nodeTo: rel.Node, apt: &rel}, shown, nil
	}
	return upgradeTarget{}, shown, fmt.Errorf("no stable homebridge apt package brings Node.js %s (%s); on the apt install Node.js comes with the package, see aptReleases in a dryRun for what each brings",
		version, want.Version)
}

// preflightUpgrade runs the preflight of a change to target.
func (r *registry) preflightUpgrade(ctx context.Context, hb Homebridge, inst installInfo, target string, t upgradeTarget) upgradePreflight {
	pf := upgradePreflight{
		preflightResult: preflightResult{Action: actionUpdate, Name: target},
		NodeFrom:        inst.NodeVersion, NodeTo: t.nodeTo,
		HomebridgeFrom: inst.Homebridge, HomebridgeTo: t.hbTo,
		IncompatiblePlugins: []incompatiblePlugin{},
	}
	if target == "homebridge" {
		pf.Method = inst.HomebridgeMethod
		pf.From, pf.To = strPtr(inst.Homebridge), strPtr(t.hbTo)
	} else {
		pf.Method = inst.NodeMethod
		pf.From, pf.To = strPtr(inst.NodeVersion), strPtr(t.nodeTo)
	}

	versionCheck(&pf.preflightResult, "homebridge", "Homebridge", inst.Homebridge, t.hbTo)
	versionCheck(&pf.preflightResult, "node", "Node.js", inst.NodeVersion, t.nodeTo)
	nodeMajorChange := nodedist.Major(inst.NodeVersion) != nodedist.Major(t.nodeTo) && t.nodeTo != ""
	pf.Rebuild = nodeMajorChange

	if t.apt != nil {
		pf.Package = &packageChange{From: inst.AptVersion, To: t.apt.Version, Node: t.apt.Node, Homebridge: t.apt.Homebridge, UI: t.apt.UI}
		pf.Package.Rollback = "the /opt/homebridge snapshot taken before the change is restored and the package held"
		if inst.AptVersion != "" {
			if rels, err := r.opts.Apt.Releases(ctx); err == nil {
				if _, ok := aptpkg.Find(rels, inst.AptVersion); ok {
					pf.Package.Rollback = "the package goes back to " + inst.AptVersion + " from the apt repository"
				}
			}
		}
		if inst.AptVersion == "" {
			pf.add("package", verdictWarn, "the installed apt package version could not be read; rollback can only restore the snapshot")
		} else if aptOlder(t.apt.Version, inst.AptVersion) {
			pf.add("package", verdictWarn, fmt.Sprintf("moves the homebridge package back from %s to %s", inst.AptVersion, t.apt.Version))
		} else {
			pf.add("package", verdictOK, fmt.Sprintf("homebridge package %s to %s (Homebridge %s, Homebridge UI %s, Node.js %s)",
				inst.AptVersion, t.apt.Version, t.apt.Homebridge, t.apt.UI, t.apt.Node))
		}
	}

	// Homebridge's own engines against the target Node.js.
	if r.opts.NPM != nil && t.hbTo != "" {
		if p, err := r.opts.NPM.Packument(ctx, homebridgePackage); err == nil {
			if v, ok := p.Versions[t.hbTo]; ok {
				engineCheck(&pf.preflightResult, "homebridge.engines.node", "Node.js", v.Engines["node"], t.nodeTo)
				if t.nodeTo != inst.NodeVersion {
					c := &pf.Checks[len(pf.Checks)-1]
					c.Detail = strings.Replace(c.Detail, "this host runs", "the change brings Node.js", 1)
				}
			}
			if adv, err := r.opts.NPM.Advisories(ctx, homebridgePackage, t.hbTo); err == nil && len(adv) > 0 {
				pf.Advisories = adv
				pf.add("advisories", verdictWarn, fmt.Sprintf("%d known vulnerabilit(ies) in Homebridge %s", len(adv), t.hbTo))
			}
			if t.hbTo != inst.Homebridge && inst.Homebridge != "" {
				if text, ok, err := r.opts.NPM.Changelog(ctx, homebridgeRepo); err == nil && ok {
					if notes := npm.BreakingNotes(text, inst.Homebridge, t.hbTo, 40); notes != "" {
						pf.BreakingChanges = untrusted("changelog:homebridge", notes)
						pf.add("breakingChanges", verdictWarn, "Homebridge's changelog mentions breaking changes between "+inst.Homebridge+" and "+t.hbTo+" (see breakingChanges)")
					}
				}
			}
		}
	}

	r.pluginCompatibility(ctx, hb, &pf, t, nodeMajorChange)

	if nodeMajorChange {
		pf.add("nativeModules", verdictWarn, fmt.Sprintf("Node.js changes major version (%d to %d): plugins with native code are rebuilt after the change", nodedist.Major(inst.NodeVersion), nodedist.Major(t.nodeTo)))
	}
	if target == "node" && pf.Method == methodHBService {
		if fv, err := semver.Parse(t.nodeTo); err == nil {
			floor, _ := semver.Parse(nodeFloor)
			if semver.Compare(fv, floor) < 0 {
				pf.add("nodeFloor", verdictBlock, "hb-service installs Node.js "+nodeFloor+" or later only")
			}
		}
		if fv, err := semver.Parse(inst.NodeVersion); err == nil {
			floor, _ := semver.Parse(nodeFloor)
			if semver.Compare(fv, floor) < 0 {
				pf.add("rollback", verdictWarn, "the running Node.js "+inst.NodeVersion+" is below "+nodeFloor+", which hb-service cannot reinstall, so there is no automatic rollback")
			}
		}
	}
	r.nodeLifeCheck(ctx, &pf, t.nodeTo)
	if pf.Method == methodApt {
		if free, err := diskFree(aptSnapshotFS); err == nil {
			switch {
			case free < aptSnapshotBlock:
				pf.add("snapshotSpace", verdictBlock, fmt.Sprintf("only %s free in %s for the snapshot of /opt/homebridge", byteSize(free), aptSnapshotFS))
			case free < aptSnapshotWarn:
				pf.add("snapshotSpace", verdictWarn, fmt.Sprintf("only %s free in %s for the snapshot of /opt/homebridge", byteSize(free), aptSnapshotFS))
			default:
				pf.add("snapshotSpace", verdictOK, byteSize(free)+" free in "+aptSnapshotFS+" for the snapshot of /opt/homebridge")
			}
		}
	}
	diskCheck(ctx, hb, &pf.preflightResult)
	pf.settle()
	return pf
}

// Snapshot space: /opt/homebridge is about 450 MB installed.
const (
	aptSnapshotFS    = "/var/backups"
	aptSnapshotBlock = 600 << 20
	aptSnapshotWarn  = 2 << 30
)

func strPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// versionCheck adds a check of a version change, when there is one.
func versionCheck(res *preflightResult, check, what, from, to string) {
	if to == "" || from == to {
		return
	}
	fv, err1 := semver.Parse(from)
	tv, err2 := semver.Parse(to)
	switch {
	case err1 != nil || err2 != nil:
		res.add(check, verdictOK, fmt.Sprintf("%s %s to %s", what, orUnknown(from), to))
	case semver.Compare(tv, fv) < 0:
		res.add(check, verdictWarn, fmt.Sprintf("moves %s back from %s to %s", what, from, to))
	case tv.Major != fv.Major:
		res.add(check, verdictWarn, fmt.Sprintf("a major %s change from %s to %s", what, from, to))
	default:
		res.add(check, verdictOK, fmt.Sprintf("%s %s to %s", what, from, to))
	}
}

func orUnknown(s string) string {
	if s == "" {
		return "(unknown)"
	}
	return s
}

func aptOlder(a, b string) bool {
	av, err1 := semver.Parse(a)
	bv, err2 := semver.Parse(b)
	return err1 == nil && err2 == nil && semver.Compare(av, bv) < 0
}

// pluginCompatibility checks every installed plugin's engines against the
// target Homebridge and Node.js versions.
func (r *registry) pluginCompatibility(ctx context.Context, hb Homebridge, pf *upgradePreflight, t upgradeTarget, nodeMajorChange bool) {
	plugins, err := hb.Plugins(ctx)
	if err != nil {
		pf.add("plugins", checkSkipped, "could not list the installed plugins: "+err.Error())
		return
	}
	native := 0
	for _, m := range plugins {
		name := pluginNameOf(m)
		if name == "" || slices.Contains(reservedPackages, name) {
			continue
		}
		engines, _ := m["engines"].(map[string]any)
		installed := deref(pluginString(m, "installedVersion"))
		var bad []string
		if rng, _ := engines["homebridge"].(string); rng != "" && t.hbTo != "" {
			if ok, err := semver.Satisfies(t.hbTo, rng); err == nil && !ok {
				bad = append(bad, "homebridge "+rng)
			}
		}
		if rng, _ := engines["node"].(string); rng != "" && t.nodeTo != "" {
			if ok, err := semver.Satisfies(t.nodeTo, rng); err == nil && !ok {
				bad = append(bad, "node "+rng)
			}
		}
		if nodeMajorChange && r.opts.NPM != nil {
			if p, err := r.opts.NPM.Packument(ctx, name); err == nil {
				if v, ok := p.Versions[installed]; ok && v.NativeCode() {
					native++
				}
			}
		}
		if len(bad) == 0 {
			continue
		}
		ip := incompatiblePlugin{Name: name, Installed: installed, Requires: strings.Join(bad, ", ")}
		ip.NewestCompatible = r.newestCompatible(ctx, name, t)
		pf.IncompatiblePlugins = append(pf.IncompatiblePlugins, ip)
	}
	if n := len(pf.IncompatiblePlugins); n > 0 {
		names := make([]string, 0, n)
		for _, ip := range pf.IncompatiblePlugins {
			s := ip.Name
			if ip.NewestCompatible != "" {
				s += " (update to " + ip.NewestCompatible + " first)"
			}
			names = append(names, s)
		}
		pf.add("plugins", verdictBlock, fmt.Sprintf("%d installed plugin(s) do not support the target versions: %s", n, strings.Join(names, "; ")))
	} else {
		pf.add("plugins", verdictOK, fmt.Sprintf("all %d installed plugins declare support for the target versions or declare none", len(plugins)))
	}
	if native > 0 {
		pf.add("nativePlugins", verdictWarn, fmt.Sprintf("%d plugin(s) build native code and are rebuilt for the new Node.js", native))
	}
}

// newestCompatible returns the newest version of name that supports the
// targets, "" when none does or npm cannot be read.
func (r *registry) newestCompatible(ctx context.Context, name string, t upgradeTarget) string {
	if r.opts.NPM == nil {
		return ""
	}
	p, err := r.opts.NPM.Packument(ctx, name)
	if err != nil {
		return ""
	}
	var best semver.Version
	found := ""
	for v, info := range p.Versions {
		sv, err := semver.Parse(v)
		if err != nil || len(sv.Prerelease) > 0 || info.Deprecated != "" {
			continue
		}
		ok := true
		if rng := info.Engines["homebridge"]; rng != "" && t.hbTo != "" {
			ok, _ = semver.Satisfies(t.hbTo, rng)
		}
		if rng := info.Engines["node"]; ok && rng != "" && t.nodeTo != "" {
			ok, _ = semver.Satisfies(t.nodeTo, rng)
		}
		if ok && (found == "" || semver.Compare(sv, best) > 0) {
			best, found = sv, v
		}
	}
	return found
}

// nodeLifeCheck warns when the target Node.js line is out of support.
func (r *registry) nodeLifeCheck(ctx context.Context, pf *upgradePreflight, nodeTo string) {
	if r.opts.Node == nil || nodeTo == "" {
		return
	}
	lines, err := r.opts.Node.Schedule(ctx)
	if err != nil {
		return
	}
	line, ok := lines[nodedist.Major(nodeTo)]
	if !ok {
		return
	}
	now := r.now()
	switch {
	case !line.End.IsZero() && now.After(line.End):
		pf.add("nodeSupport", verdictWarn, fmt.Sprintf("Node.js %d reached end of life on %s", line.Major, line.End.Format(time.DateOnly)))
	case line.LTS.IsZero():
		pf.add("nodeSupport", verdictWarn, fmt.Sprintf("Node.js %d is not an LTS line (supported until %s)", line.Major, line.End.Format(time.DateOnly)))
	default:
		pf.add("nodeSupport", verdictOK, fmt.Sprintf("Node.js %d is supported until %s", line.Major, line.End.Format(time.DateOnly)))
	}
}

// homebridgeVersionNow reads the running Homebridge version.
func homebridgeVersionNow(ctx context.Context, hb Homebridge) string {
	return currentVersions(ctx, hb).homebridge
}
