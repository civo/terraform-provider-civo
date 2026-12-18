package volume

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/civo/civogo"
	"github.com/civo/terraform-provider-civo/internal/utils"
	"github.com/hashicorp/terraform-plugin-sdk/v2/diag"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
)

// volumeResourceDescription is the one-line resource summary (schema + docs front matter).
const volumeResourceDescription = "Provides a Civo volume which can be attached to an instance in order to provide expanded storage."

// ResourceVolume function returns a schema.Resource that represents a Volume.
// This can be used to create, read, update, and delete operations for a Volume in the infrastructure.
func ResourceVolume() *schema.Resource {
	return &schema.Resource{
		Description: volumeResourceDescription,
		Schema: map[string]*schema.Schema{
			"name": {
				Type:         schema.TypeString,
				Required:     true,
				Description:  "A name that you wish to use to refer to this volume",
				ValidateFunc: utils.ValidateName,
			},
			"size_gb": {
				Type:        schema.TypeInt,
				Required:    true,
				Description: "A minimum of 1 and a maximum of your available disk space from your quota specifies the size of the volume in gigabytes. Increases are applied in place: on a detached volume, and on a volume attached to a running instance when its volume type supports online expansion. Otherwise the API refuses the resize with `volume_onlie_resize` (detach the volume or move it to an expandable volume type) or `volume_resize_requires_running_instance` (start the instance). Decreases are rejected at plan time; recreate the volume with `terraform apply -replace` for a smaller size.",
			},
			"region": {
				Type:             schema.TypeString,
				Optional:         true,
				Computed:         true,
				Description:      "The region for the volume, if not declare we use the region in declared in the provider.",
				DiffSuppressFunc: utils.IgnoreCaseDiff,
			},
			"network_id": {
				Type:        schema.TypeString,
				Required:    true,
				Description: "The network that the volume belongs to. On a network with no instance, cluster, or database yet, the volume may stay in `creating` until one exists or the volume is attached; that is a successful create.",
			},
			// Computed resource
			"mount_point": {
				Type:        schema.TypeString,
				Computed:    true,
				Description: "The mount point of the volume (from instance's perspective)",
			},
			"status": {
				Type:        schema.TypeString,
				Computed:    true,
				Description: "The volume status reported by the API (for example `creating` or `available`)",
			},
			"volume_type": {
				Type:        schema.TypeString,
				Optional:    true,
				Description: "The type of the volume",
			},
		},
		CreateContext: resourceVolumeCreate,
		ReadContext:   resourceVolumeRead,
		UpdateContext: resourceVolumeUpdate,
		DeleteContext: resourceVolumeDelete,
		CustomizeDiff: customizeDiffVolume,
		Importer: &schema.ResourceImporter{
			State: resourceVolumeImport,
		},
		Timeouts: &schema.ResourceTimeout{
			Create: schema.DefaultTimeout(60 * time.Minute),
			Update: schema.DefaultTimeout(60 * time.Minute),
		},
	}
}

// customizeDiffVolume rejects a size decrease at plan time. Volume size is additive only: the API
// refuses a shrink, so failing the plan is friendlier than failing the apply. A size that is not
// known yet at plan time (derived from another resource's computed attribute) reads as zero through
// GetChange, so it is left alone here and checked by the API at apply.
func customizeDiffVolume(_ context.Context, diff *schema.ResourceDiff, _ interface{}) error {
	if diff.Id() == "" || !diff.NewValueKnown("size_gb") || !diff.HasChange("size_gb") {
		return nil
	}
	oldSize, newSize := diff.GetChange("size_gb")
	if newSize.(int) < oldSize.(int) {
		return fmt.Errorf("size_gb cannot be decreased (from %d to %d): volume size is additive only. "+
			"To get a smaller volume, recreate it with `terraform apply -replace=<address of this civo_volume>`. "+
			"This also applies right after an import whose configuration declares less than the real size: set size_gb to the real size first",
			oldSize.(int), newSize.(int))
	}
	return nil
}

// function to create the new volume
func resourceVolumeCreate(ctx context.Context, d *schema.ResourceData, m interface{}) diag.Diagnostics {
	apiClient := m.(*civogo.Client)

	apiClient, err := utils.RegionalClient(apiClient, utils.ResolveRegion(d, utils.NetworkRef("network_id")))
	if err != nil {
		return diag.FromErr(err)
	}

	log.Printf("[INFO] configuring the volume %s", d.Get("name").(string))

	config := &civogo.VolumeConfig{
		Name:          d.Get("name").(string),
		SizeGigabytes: d.Get("size_gb").(int),
		NetworkID:     d.Get("network_id").(string),
		Region:        apiClient.Region,
	}

	if v, ok := d.GetOk("volume_type"); ok {
		config.VolumeType = v.(string)
	}

	_, err = apiClient.FindNetwork(config.NetworkID)
	if err != nil {
		return diag.Errorf("[ERR] Unable to find network ID %q in %q region", config.NetworkID, config.Region)
	}

	volume, err := apiClient.NewVolume(config)
	if err != nil {
		return diag.Errorf("[ERR] failed to create a new volume: %s", err)
	}

	d.SetId(volume.ID)

	acceptedCreating, err := waitForVolumeCreate(ctx, apiClient.FindVolume, d.Id())
	if err != nil {
		return diag.Errorf("error waiting for volume (%s) to be created: %s", d.Id(), err)
	}

	diags := resourceVolumeRead(ctx, d, m)
	// The volume can become available between the wait and this read. Warn only
	// when the status stored in state is still creating.
	if acceptedCreating && !diags.HasError() && d.Get("status").(string) == "creating" {
		diags = append(diag.Diagnostics{{
			Severity: diag.Warning,
			Summary:  fmt.Sprintf("Volume %s is still creating", d.Id()),
			Detail: "Create finished while the volume status is still creating. This is expected when the network has no instance, cluster, or database yet. " +
				"The volume usually becomes available once compute exists in the network or the volume is attached. Check the volume status before relying on it.",
		}}, diags...)
	}
	return diags
}

// function to read the volume
func resourceVolumeRead(_ context.Context, d *schema.ResourceData, m interface{}) diag.Diagnostics {
	apiClient := m.(*civogo.Client)

	apiClient, err := utils.RegionalClient(apiClient, utils.ResolveRegion(d))
	if err != nil {
		return diag.FromErr(err)
	}

	log.Printf("[INFO] retrieving the volume %s", d.Id())
	resp, err := apiClient.FindVolume(d.Id())
	if err != nil {
		if resp == nil {
			d.SetId("")
			return nil
		}
		return diag.Errorf("[ERR] failed retrieving the volume: %s", err)
	}

	d.Set("name", resp.Name)
	d.Set("network_id", resp.NetworkID)
	d.Set("size_gb", resp.SizeGigabytes)
	d.Set("mount_point", resp.MountPoint)
	d.Set("volume_type", resp.VolumeType)
	d.Set("status", resp.Status)

	return nil
}

// function to update the volume
func resourceVolumeUpdate(ctx context.Context, d *schema.ResourceData, m interface{}) diag.Diagnostics {

	apiClient := m.(*civogo.Client)

	apiClient, err := utils.RegionalClient(apiClient, utils.ResolveRegion(d))
	if err != nil {
		return diag.FromErr(err)
	}

	// The SDK writes the planned configuration into state when Update returns an error, even
	// without a d.Set. Nothing below changes the volume until the API has accepted the resize, so
	// until then an error must leave the state as it was: a refused size, or a name or network
	// change, is not recorded as done.
	d.Partial(true)

	// Guards for changes the API does not support run before anything is mutated, so a plan that
	// combines one of them with a size change does not resize and then fail.
	if d.HasChange("network_id") {
		return diag.Errorf("[ERR] Network change for volume is not supported at this moment")
	}
	if d.HasChange("name") {
		return diag.Errorf("[ERR] Name change for volume is not supported at this moment")
	}

	if d.HasChange("size_gb") {
		log.Printf("[INFO] retrieving the volume %s", d.Id())
		resp, err := apiClient.FindVolume(d.Id())
		if err != nil {
			return diag.Errorf("[ERR] failed retrieving the volume: %s", err)
		}
		find := func() (*civogo.Volume, error) { return apiClient.FindVolume(d.Id()) }

		// An earlier resize may still be running, for instance when a previous apply timed out
		// while following it. A second request now would be refused on a detached volume, and on
		// an attached one it would be admitted and cancel the running grow; in either case the
		// stale resizing status would pass for evidence of the new request. Wait for the earlier
		// one to settle first, and take that read as the baseline of this request.
		if resizeOutstanding(resp) {
			resp, err = waitForVolumeToSettle(ctx, d.Id(), resizeWait{find: find, poll: resizePoll})
			if err != nil {
				return diag.Errorf("[ERR] volume %s is still carrying out an earlier resize: %s", d.Id(), err)
			}
		}

		// Resize in place, attached or not. The API grows a detached volume with a clone-and-swap,
		// and a volume attached to a running instance online when its volume type supports
		// expansion; when it cannot, it refuses with volume_onlie_resize or
		// volume_resize_requires_running_instance (see the size_gb description), and that verdict is
		// returned to the user rather than worked around with a detach / resize / re-attach cycle.
		newSize := d.Get("size_gb").(int)
		log.Printf("[INFO] resizing the volume %s to %dGB (attached to %q)", d.Id(), newSize, resp.InstanceID)
		if _, err := apiClient.ResizeVolume(d.Id(), newSize); err != nil {
			return diag.Errorf("[ERR] failed to resize the volume %s to %dGB: %s%s", d.Id(), newSize, err, resizeRefusalHint(err))
		}
		// The request is accepted from here on: record the new size now, so an error while waiting
		// below does not leave the old size in state and re-issue the resize on the next apply.
		d.Partial(false)
		if err := d.Set("size_gb", newSize); err != nil {
			return diag.FromErr(err)
		}

		w := resizeWait{
			find:      find,
			baseline:  resp,
			requested: newSize,
			grace:     resizeGraceWindow,
			gracePoll: resizeGracePoll,
			poll:      resizePoll,
		}
		confirmed, err := waitForVolumeResize(ctx, d.Id(), w)
		if err != nil {
			return diag.Errorf("[ERR] resizing the volume %s to %dGB: %s", d.Id(), newSize, err)
		}
		if !confirmed {
			diags := diag.Diagnostics{{
				Severity: diag.Warning,
				Summary:  fmt.Sprintf("Resize of volume %s to %dGB accepted but not confirmed", d.Id(), newSize),
				Detail: fmt.Sprintf("The API accepted the resize but the volume did not report any progress within %s, and this API version does not report the delivered size. "+
					"Verify the volume's size before relying on it (civo volume ls, or the dashboard).", resizeGraceWindow),
			}}
			return append(diags, resourceVolumeRead(ctx, d, m)...)
		}
	}

	d.Partial(false)
	return resourceVolumeRead(ctx, d, m)
}

// resizeRefusalCodes are the API codes of the detach-to-resize refusal: the misspelling the API
// ships today, and the spelling it would take if the typo were fixed, so the hint survives that.
var resizeRefusalCodes = []string{"volume_onlie_resize", "volume_online_resize"}

// resizeRefusalHint spells out, on the API's detach-to-resize refusal, that the provider no longer
// detaches the volume on the user's behalf, and what to do instead. civogo has no typed error for
// the code, so it is matched on the error text. Empty for every other error.
func resizeRefusalHint(err error) string {
	if err == nil {
		return ""
	}
	refused := false
	for _, code := range resizeRefusalCodes {
		refused = refused || strings.Contains(err.Error(), code)
	}
	if !refused {
		return ""
	}
	return ". Note: this provider version resizes in place and no longer detaches the volume for you. " +
		"Detach it first (with civo_volume_attachment: remove the attachment from the configuration and apply, resize, then add it back), " +
		"or move the volume to a volume type that supports online expansion"
}

// Timings for waitForVolumeResize. The API accepts a resize before the platform picks it up, so
// the first polls after ResizeVolume returns usually still read the previous state.
const (
	resizeGraceWindow = 60 * time.Second
	resizeGracePoll   = 5 * time.Second
	resizePoll        = 10 * time.Second
)

// Volume status the platform reports while it is carrying a resize out.
const volumeStatusResizing = "resizing"

// resizeWait describes one resize to follow: the volume as it was read just before the request
// (baseline), the size that was requested, and the polling cadence. now and sleep are injectable
// for tests; nil means the real clock.
type resizeWait struct {
	find      func() (*civogo.Volume, error)
	baseline  *civogo.Volume
	requested int
	grace     time.Duration
	gracePoll time.Duration
	poll      time.Duration
	now       func() time.Time
	sleep     func(context.Context, time.Duration) error
}

// resizeOf returns the volume's resize outcome when it belongs to this request, nil when the
// volume reports none or only the outcome of an earlier resize (same timestamp as the baseline).
func (w resizeWait) resizeOf(v *civogo.Volume) *civogo.VolumeResize {
	r := v.Resize
	if r == nil {
		return nil
	}
	if b := w.baseline.Resize; b != nil && r.UpdatedAt.Equal(b.UpdatedAt) && r.State == b.State {
		return nil
	}
	return r
}

// delivered reports whether the volume says it now provides at least the requested size. Zero
// means the API does not report the delivered size at all.
func (w resizeWait) delivered(v *civogo.Volume) bool {
	return v.DeliveredSizeGigabytes > 0 && v.DeliveredSizeGigabytes >= w.requested
}

// evidence reports whether the volume shows that this request has been picked up: the resizing
// status, or a resize outcome newer than the baseline's. The delivered size alone is not evidence:
// the API falls back to the requested size when the platform has not reported one, so it can read
// as delivered before anything happened. A migrating status alone is not evidence either, it
// belongs to volume-type migrations.
func (w resizeWait) evidence(v *civogo.Volume) bool {
	return v.Status == volumeStatusResizing || w.resizeOf(v) != nil
}

// waitForVolumeResize follows a resize the API has accepted until it is delivered or has failed.
// It returns true when the volume confirms the new size (the resize outcome says completed, the
// delivered size reached the request once the resizing status cleared and no outcome of this
// request says otherwise, or, on an API that reports neither, the resizing status was seen and
// has cleared), an error when the resize settled without delivering, when the context
// ends, or when the volume cannot be read, and false with no error when the volume showed no sign
// of the request within the grace window and reports no delivered size: the caller then warns
// rather than claims success. A resize outcome that predates the request is never judged.
func waitForVolumeResize(ctx context.Context, id string, w resizeWait) (bool, error) {
	if w.now == nil {
		w.now = time.Now
	}
	if w.sleep == nil {
		w.sleep = sleepContext
	}
	if w.baseline == nil {
		w.baseline = &civogo.Volume{}
	}

	start := w.now()
	seen := false
	for {
		v, err := w.find()
		if err != nil {
			return false, fmt.Errorf("reading the volume while waiting for the resize: %w", err)
		}
		if w.evidence(v) {
			seen = true
		}

		// Order matters: an outcome of this request is the authoritative verdict and is judged
		// first. The delivered size decides only once the status has left resizing and this
		// request has no outcome of its own, because the API serves the requested size as the
		// delivered size until the platform reports one, which would otherwise confirm a resize
		// still running, or hide one that failed.
		own := w.resizeOf(v)
		switch {
		case seen && own != nil && own.Settled():
			if own.Succeeded() {
				return true, nil
			}
			msg := fmt.Sprintf("the resize %s (%s)", own.State, own.Reason)
			if own.Message != "" {
				msg += ": " + own.Message
			}
			if v.DeliveredSizeGigabytes > 0 {
				msg += fmt.Sprintf("; the volume still delivers %dGB of the %dGB requested", v.DeliveredSizeGigabytes, w.requested)
			}
			return false, errors.New(msg)
		case seen && own == nil && v.Status != volumeStatusResizing && w.delivered(v):
			return true, nil
		case seen && v.Status != volumeStatusResizing && v.Resize == nil && v.DeliveredSizeGigabytes == 0:
			// An API that reports neither the delivered size nor the outcome: the resizing
			// status was seen and has cleared, which is all it can tell.
			return true, nil
		case !seen && w.now().Sub(start) >= w.grace:
			if w.baseline.DeliveredSizeGigabytes > 0 || v.DeliveredSizeGigabytes > 0 {
				// The API reports the delivered size, so the request will show up as evidence
				// when it is picked up: keep waiting for it within the context's deadline. The
				// delivered size itself cannot end the wait here: the API serves the requested
				// size as the delivered size until the platform reports one, so trusting it
				// would confirm a request the platform never looked at. Nor can a resize that
				// finished between two polls be missed: the outcome and the delivered size come
				// from the same platform record, so a delivered resize always carries its
				// completed outcome, which is evidence on the next read.
				break
			}
			log.Printf("[WARN] volume %s showed no sign of the resize within %s and the API reports no delivered size", id, w.grace)
			return false, nil
		}

		interval := w.poll
		if !seen {
			interval = w.gracePoll
		}
		if err := w.sleep(ctx, interval); err != nil {
			return false, fmt.Errorf("gave up waiting for the resize (last status %q, delivered %dGB of %dGB): %w", v.Status, v.DeliveredSizeGigabytes, w.requested, err)
		}
	}
}

// resizeOutstanding reports whether the volume is still carrying out an earlier resize: the
// resizing status, or a resize outcome that says in progress.
func resizeOutstanding(v *civogo.Volume) bool {
	return v.Status == volumeStatusResizing || !v.Resize.Settled()
}

// waitForVolumeToSettle polls the volume until no earlier resize is outstanding and returns that
// read, so it can serve as the baseline of a new request. It gives up when the context ends or the
// volume cannot be read.
func waitForVolumeToSettle(ctx context.Context, id string, w resizeWait) (*civogo.Volume, error) {
	if w.sleep == nil {
		w.sleep = sleepContext
	}
	for {
		v, err := w.find()
		if err != nil {
			return nil, fmt.Errorf("reading the volume while waiting for an earlier resize to settle: %w", err)
		}
		if !resizeOutstanding(v) {
			return v, nil
		}
		log.Printf("[INFO] volume %s is still carrying out an earlier resize (status %q); waiting for it to settle before resizing again", id, v.Status)
		if err := w.sleep(ctx, w.poll); err != nil {
			return nil, fmt.Errorf("gave up waiting for the earlier resize to settle (status %q): %w", v.Status, err)
		}
	}
}

// sleepContext sleeps for d or until ctx ends, returning ctx.Err() in the latter case.
func sleepContext(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// function to delete the volume
func resourceVolumeDelete(_ context.Context, d *schema.ResourceData, m interface{}) diag.Diagnostics {
	apiClient := m.(*civogo.Client)

	apiClient, err := utils.RegionalClient(apiClient, utils.ResolveRegion(d))
	if err != nil {
		return diag.FromErr(err)
	}

	log.Printf("[INFO] deleting the volume %s", d.Id())
	_, err = apiClient.DeleteVolume(d.Id())
	if err != nil {
		return diag.Errorf("[ERR] an error occurred while trying to delete the volume %s", err)
	}
	return nil
}

// custom import to able to import a volume
func resourceVolumeImport(d *schema.ResourceData, m interface{}) ([]*schema.ResourceData, error) {
	apiClient := m.(*civogo.Client)
	regions, err := apiClient.ListRegions()
	if err != nil {
		return nil, err
	}

	volumeFound := false
	for _, region := range regions {
		if volumeFound {
			break
		}

		currentRegion := region.Code
		apiClient, err = utils.RegionalClient(apiClient, utils.WithRegion(currentRegion))
		if err != nil {
			return nil, err
		}

		volumes, err := apiClient.ListVolumes()
		if err != nil {
			return nil, err
		}

		for _, volume := range volumes {
			if volume.ID == d.Id() {
				volumeFound = true
				d.SetId(volume.ID)
				d.Set("name", volume.Name)
				d.Set("network_id", volume.NetworkID)
				d.Set("region", currentRegion)
				d.Set("size_gb", volume.SizeGigabytes)
				d.Set("mount_point", volume.MountPoint)
				d.Set("status", volume.Status)
			}
		}
	}

	if !volumeFound {
		return nil, fmt.Errorf("[ERR] Volume %s not found", d.Id())
	}

	return []*schema.ResourceData{d}, nil
}

// Defaults for waitForVolumeCreate. Package-level so unit tests can shrink them.
var (
	// volumeCreatePreferAvailable is how long create prefers waiting for
	// "available" before accepting a stable "creating" status. The platform only
	// finishes provisioning once the network has a compute host (or the volume is
	// attached); empty networks never leave "creating" (#420 / #213). Preferring
	// "available" first keeps same-apply attachment reliable when compute exists.
	// The window is capped by the create context deadline, so a shorter create
	// timeout does not wait the full two minutes.
	volumeCreatePreferAvailable = 2 * time.Minute
	volumeCreatePollInterval    = 3 * time.Second
	// volumeCreateNotFoundGrace tolerates FindVolume missing the new ID while
	// the list API catches up (ZeroMatchesError is not transient).
	volumeCreateNotFoundGrace = 30 * time.Second
	// volumeCreateEmptyStatusLimit fails create after this many consecutive
	// empty-status reads so we do not wait the full create timeout.
	volumeCreateEmptyStatusLimit = 20
)

// waitForVolumeCreate polls until the volume is "available", or until it has
// stayed in "creating" past the prefer window (empty-network case).
// The create timeout is the context deadline set by the SDK; this wait does
// not keep a separate deadline. If that timeout is shorter than the prefer
// window and the volume is still "creating" when the deadline fires, create
// succeeds and the caller warns. An empty status with no prior status is an
// error (after emptyStatusLimit consecutive empty reads, or at the deadline).
// A canceled context fails the wait. Transient API errors keep polling.
// Not-found is retried only during volumeCreateNotFoundGrace.
// acceptedCreating is true when create succeeds while the volume is still creating.
func waitForVolumeCreate(ctx context.Context, findVolume func(string) (*civogo.Volume, error), volumeID string) (bool, error) {
	preferAvailable := volumeCreatePreferAvailable
	if deadline, ok := ctx.Deadline(); ok {
		if remaining := time.Until(deadline); remaining > 0 && remaining < preferAvailable {
			preferAvailable = remaining
		}
	}
	pollInterval := volumeCreatePollInterval
	notFoundGrace := volumeCreateNotFoundGrace
	emptyLimit := volumeCreateEmptyStatusLimit
	if emptyLimit <= 0 {
		emptyLimit = 20
	}

	start := time.Now()
	lastStatus := ""
	emptyStreak := 0

	isNotFound := func(err error) bool {
		return errors.Is(err, civogo.ZeroMatchesError) || errors.Is(err, civogo.DatabaseVolumeNotFoundError)
	}

	read := func() (*civogo.Volume, error) {
		resp, err := findVolume(volumeID)
		if err != nil {
			if utils.IsTransientError(err) {
				log.Printf("[WARN] transient error reading volume %s, retrying: %s", volumeID, err)
				return nil, nil
			}
			if isNotFound(err) && time.Since(start) < notFoundGrace {
				log.Printf("[WARN] volume %s not listed yet, retrying: %s", volumeID, err)
				return nil, nil
			}
			return nil, err
		}
		if resp.Status != "" {
			lastStatus = resp.Status
			emptyStreak = 0
		}
		return resp, nil
	}

	acceptCreating := func() (bool, bool, error) {
		log.Printf("[INFO] volume %s still creating; treating as created (network may have no compute yet)", volumeID)
		return true, true, nil
	}

	fromLastStatus := func(atDeadline bool) (done bool, accepted bool, err error) {
		switch lastStatus {
		case "available":
			return true, false, nil
		case "creating":
			return acceptCreating()
		default:
			if atDeadline {
				return true, false, fmt.Errorf("timed out waiting for volume %s to be created: no status was returned", volumeID)
			}
			return true, false, fmt.Errorf("timed out waiting for volume %s to be created: API returned an empty status", volumeID)
		}
	}

	decide := func(resp *civogo.Volume, deadlineReached bool) (done bool, accepted bool, err error) {
		if resp == nil {
			if !deadlineReached {
				return false, false, nil
			}
			return fromLastStatus(true)
		}
		switch resp.Status {
		case "available":
			return true, false, nil
		case "creating":
			if deadlineReached || time.Since(start) >= preferAvailable {
				return acceptCreating()
			}
			return false, false, nil
		case "":
			emptyStreak++
			if !deadlineReached && emptyStreak < emptyLimit {
				return false, false, nil
			}
			return fromLastStatus(deadlineReached)
		default:
			return true, false, fmt.Errorf("unexpected volume status %q", resp.Status)
		}
	}

	finishDeadline := func() (bool, error) {
		resp, err := read()
		if err != nil {
			return false, fmt.Errorf("create wait ended: last read: %w", err)
		}
		_, accepted, err := decide(resp, true)
		return accepted, err
	}

	// Match the old StateChangeConf Delay so the list API can include the new volume.
	select {
	case <-ctx.Done():
		if errors.Is(ctx.Err(), context.Canceled) {
			return false, ctx.Err()
		}
		return finishDeadline()
	case <-time.After(pollInterval):
	}

	poll := func() (bool, bool, error) {
		resp, err := read()
		if err != nil {
			return true, false, err
		}
		return decide(resp, false)
	}

	if done, accepted, err := poll(); err != nil || done {
		return accepted, err
	}

	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.Canceled) {
				return false, ctx.Err()
			}
			return finishDeadline()
		case <-ticker.C:
			if done, accepted, err := poll(); err != nil || done {
				return accepted, err
			}
		}
	}
}
