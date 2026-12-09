package database

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/civo/civogo"
	"github.com/civo/terraform-provider-civo/internal/utils"
	"github.com/hashicorp/terraform-plugin-sdk/v2/diag"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/resource"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/validation"
)

// ResourceDatabase The Database resource represents an Database object
// and with it you can handle the Database created with Terraform.
func ResourceDatabase() *schema.Resource {
	return &schema.Resource{
		Schema: map[string]*schema.Schema{
			"name": {
				Type:         schema.TypeString,
				Required:     true,
				ForceNew:     true,
				ValidateFunc: validation.NoZeroValues,
				Description:  "Name of the database",
			},
			"size": {
				Type:         schema.TypeString,
				Required:     true,
				ValidateFunc: validation.NoZeroValues,
				Description:  "Size of the database",
			},
			"engine": {
				Type:         schema.TypeString,
				Required:     true,
				Description:  "The engine of the database",
				ValidateFunc: validation.NoZeroValues,
			},
			"version": {
				Type:         schema.TypeString,
				Required:     true,
				Description:  "The version of the database. Changing it on a PostgreSQL database upgrades the database in place to that newer major version: a backup is taken first and kept, and the database is down for a few minutes while its data is upgraded. There is no downgrade, and other engines cannot change their version",
				ValidateFunc: validation.NoZeroValues,
			},
			"network_id": {
				Type:        schema.TypeString,
				Optional:    true,
				Computed:    true,
				Description: "The id of the associated network",
				ForceNew:    true,
			},
			"nodes": {
				Type:         schema.TypeInt,
				Required:     true,
				ValidateFunc: validation.NoZeroValues,
				Description:  "Count of nodes",
			},
			"firewall_id": {
				Type:        schema.TypeString,
				Optional:    true,
				Computed:    true,
				Description: "The ID of the firewall to use, from the current list. If left blank or not sent, the default firewall will be used (open to all)",
			},
			"region": {
				Type:             schema.TypeString,
				Computed:         true,
				Optional:         true,
				Description:      "The region where the database will be created.",
				DiffSuppressFunc: utils.IgnoreCaseDiff,
			},
			"username": {
				Type:        schema.TypeString,
				Computed:    true,
				Description: "The username of the database",
			},
			"password": {
				Type:        schema.TypeString,
				Computed:    true,
				Sensitive:   true,
				Description: "The password of the database",
			},
			"endpoint": {
				Type:        schema.TypeString,
				Computed:    true,
				Description: "The endpoint of the database",
			},
			"dns_endpoint": {
				Type:        schema.TypeString,
				Computed:    true,
				Description: "The DNS endpoint of the database",
			},
			"port": {
				Type:        schema.TypeInt,
				Computed:    true,
				Description: "The port of the database",
			},
			"status": {
				Type:        schema.TypeString,
				Computed:    true,
				Description: "The status of the database",
			},
			"private_ipv4": {
				Type:        schema.TypeString,
				Computed:    true,
				Description: "The private IPv4 address for the database",
			},
		},
		CreateContext: resourceDatabaseCreate,
		ReadContext:   resourceDatabaseRead,
		UpdateContext: resourceDatabaseUpdate,
		DeleteContext: resourceDatabaseDelete,
		Importer: &schema.ResourceImporter{
			StateContext: schema.ImportStatePassthroughContext,
		},
		Timeouts: &schema.ResourceTimeout{
			Create: schema.DefaultTimeout(30 * time.Minute),
			Update: schema.DefaultTimeout(30 * time.Minute),
			Delete: schema.DefaultTimeout(30 * time.Minute),
		},
	}
}

// function to create a database
func resourceDatabaseCreate(ctx context.Context, d *schema.ResourceData, m interface{}) diag.Diagnostics {
	apiClient := m.(*civogo.Client)

	apiClient, err := utils.RegionalClient(apiClient, utils.ResolveRegion(d, utils.NetworkRef("network_id"), utils.FirewallRef("firewall_id")))
	if err != nil {
		return diag.FromErr(err)
	}

	log.Printf("[INFO] configuring the database %s", d.Get("name").(string))

	config := &civogo.CreateDatabaseRequest{
		Name:            d.Get("name").(string),
		Software:        d.Get("engine").(string),
		SoftwareVersion: d.Get("version").(string),
		Region:          apiClient.Region,
	}

	if attr, ok := d.GetOk("nodes"); ok {
		config.Nodes = attr.(int)
	}

	if attr, ok := d.GetOk("size"); ok {
		config.Size = attr.(string)
	}

	if networtID, ok := d.GetOk("network_id"); ok {
		config.NetworkID = networtID.(string)
	} else {
		defaultNetwork, err := apiClient.GetDefaultNetwork()
		if err != nil {
			return diag.Errorf("[ERR] failed to get the default network: %s", err)
		}
		config.NetworkID = defaultNetwork.ID
	}

	if attr, ok := d.GetOk("firewall_id"); ok {
		firewallID := attr.(string)
		firewall, err := apiClient.FindFirewall(firewallID)
		if err != nil {
			return diag.Errorf("[ERR] unable to find firewall - %s", err)
		}

		if firewall.NetworkID != config.NetworkID {
			return diag.Errorf("[ERR] firewall %s is not part of network %s", firewall.ID, config.NetworkID)
		}

		config.FirewallID = firewallID
	}

	log.Printf("[INFO] creating the Database %s", d.Get("name").(string))
	database, err := apiClient.NewDatabase(config)
	if err != nil {
		return diag.Errorf("[ERR] failed to create Database: %s", err)
	}

	d.SetId(database.ID)

	createStateConf := &resource.StateChangeConf{
		Pending: []string{"Pending"},
		Target:  []string{"Ready"},
		Refresh: func() (interface{}, string, error) {
			resp, err := apiClient.GetDatabase(d.Id())
			if err != nil {
				return 0, "", err
			}
			return resp, resp.Status, nil
		},
		Timeout:        60 * time.Minute,
		Delay:          3 * time.Second,
		MinTimeout:     3 * time.Second,
		NotFoundChecks: 60,
	}
	_, err = createStateConf.WaitForStateContext(ctx)
	if err != nil {
		return diag.Errorf("error waiting for Database (%s) to be created: %s", d.Id(), err)
	}

	return resourceDatabaseRead(ctx, d, m)
}

// Function to Update the database
func resourceDatabaseUpdate(ctx context.Context, d *schema.ResourceData, m interface{}) diag.Diagnostics {
	apiClient := m.(*civogo.Client)

	apiClient, err := utils.RegionalClient(apiClient, utils.ResolveRegion(d))
	if err != nil {
		return diag.FromErr(err)
	}

	_, err = apiClient.FindDatabase(d.Id())
	if err != nil {
		return diag.Errorf("[ERR] failed to find Database: %s", err)
	}

	// The version goes first: the upgrade needs the database ready, which it
	// is not while another change is applied.
	if d.HasChange("version") {
		target := d.Get("version").(string)
		log.Printf("[INFO] upgrading the Database %s to version %s", d.Id(), target)
		if err := upgradeDatabaseVersion(ctx, apiClient, d.Id(), d.Get("engine").(string), target, d.Timeout(schema.TimeoutUpdate)); err != nil {
			// Keep the prior state: without this the planned version is
			// saved although the database still runs the old one, and the
			// next plan shows nothing to do.
			d.Partial(true)
			return diag.Errorf("[ERR] %s", err)
		}
	}

	if !d.HasChanges("nodes", "name", "firewall_id") {
		return resourceDatabaseRead(ctx, d, m)
	}

	config := &civogo.UpdateDatabaseRequest{
		Region: apiClient.Region,
	}

	if d.HasChange("nodes") {
		nodes := d.Get("nodes").(int)
		config.Nodes = &nodes
	}

	if d.HasChange("name") {
		name := d.Get("name").(string)
		config.Name = name
	}

	if d.HasChange("firewall_id") {
		firewallID := d.Get("firewall_id").(string)
		config.FirewallID = firewallID
	}

	log.Printf("[INFO] updating the Database %s", d.Id())
	_, err = apiClient.UpdateDatabase(d.Id(), config)
	if err != nil {
		// Keep the prior state here too; the next refresh picks up a
		// version upgrade that completed above.
		d.Partial(true)
		return diag.Errorf("[ERR] failed to update Database: %s", err)
	}

	return resourceDatabaseRead(ctx, d, m)
}

// Function to Read the database
func resourceDatabaseRead(ctx context.Context, d *schema.ResourceData, m interface{}) diag.Diagnostics {
	apiClient := m.(*civogo.Client)

	apiClient, err := utils.RegionalClient(apiClient, utils.ResolveRegion(d))
	if err != nil {
		return diag.FromErr(err)
	}

	log.Printf("[INFO] retriving the Database %s", d.Id())
	resp, err := apiClient.GetDatabase(d.Id())
	if err != nil {
		if resp == nil {
			d.SetId("")
			return nil
		}
		return diag.Errorf("[ERR] failed to retrive the Database: %s", err)
	}

	d.Set("name", resp.Name)
	d.Set("size", resp.Size)
	d.Set("nodes", resp.Nodes)
	d.Set("engine", resp.Software)
	d.Set("version", resp.SoftwareVersion)
	d.Set("network_id", resp.NetworkID)
	d.Set("firewall_id", resp.FirewallID)
	d.Set("region", apiClient.Region)
	d.Set("username", resp.Username)
	d.Set("password", resp.Password)
	d.Set("endpoint", resp.PublicIPv4)
	d.Set("dns_endpoint", fmt.Sprintf("%s.db.civo.com", resp.ID))
	d.Set("port", resp.Port)
	d.Set("status", resp.Status)
	d.Set("private_ipv4", resp.PrivateIPv4)

	return nil
}

// Function to delete the database
func resourceDatabaseDelete(ctx context.Context, d *schema.ResourceData, m interface{}) diag.Diagnostics {
	apiClient := m.(*civogo.Client)

	apiClient, err := utils.RegionalClient(apiClient, utils.ResolveRegion(d))
	if err != nil {
		return diag.FromErr(err)
	}

	log.Printf("[INFO] deleting the Database %s", d.Id())
	_, err = apiClient.DeleteDatabase(d.Id())
	if err != nil {
		return diag.Errorf("[ERR] an error occurred while trying to delete the Database %s", d.Id())
	}

	// Wait for the database to be completely gone. Deleting it is asynchronous,
	// so returning early races the teardown of the network and firewall it
	// references, which the API then refuses to delete as still in use.
	deleteStateConf := &resource.StateChangeConf{
		Pending: []string{"exists"},
		Target:  []string{"deleted"},
		Refresh: func() (interface{}, string, error) {
			resp, err := apiClient.GetDatabase(d.Id())
			if err != nil {
				if isDatabaseNotFound(err) {
					return 0, "deleted", nil
				}
				return 0, "", err
			}
			return resp, "exists", nil
		},
		Timeout:        60 * time.Minute,
		Delay:          3 * time.Second,
		MinTimeout:     3 * time.Second,
		NotFoundChecks: 60,
	}
	_, err = deleteStateConf.WaitForStateContext(ctx)
	if err != nil {
		return diag.Errorf("error waiting for Database (%s) to be deleted: %s", d.Id(), err)
	}

	return nil
}

// isDatabaseNotFound reports whether err from GetDatabase means the database no
// longer exists. civogo has no dedicated error for the API's 404 here, so the
// error code has to be matched directly.
func isDatabaseNotFound(err error) bool {
	return errors.Is(err, civogo.ZeroMatchesError) ||
		utils.APIErrorCode(err) == "database_database_find"
}
