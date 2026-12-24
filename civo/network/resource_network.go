package network

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/civo/civogo"
	"github.com/civo/terraform-provider-civo/internal/utils"
	"github.com/hashicorp/terraform-plugin-sdk/v2/diag"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/retry"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
)

// ResourceNetwork function returns a schema.Resource that represents a Network.
// This can be used to create, read, update, and delete operations for a Network in the infrastructure.
func ResourceNetwork() *schema.Resource {
	return &schema.Resource{
		Description: "Provides a Civo network resource. This can be used to create, modify, and delete networks.",
		Schema: map[string]*schema.Schema{
			"label": {
				Type:         schema.TypeString,
				Required:     true,
				Description:  "Name for the network",
				ValidateFunc: utils.ValidateName,
			},
			"region": {
				Type:             schema.TypeString,
				Optional:         true,
				ForceNew:         true,
				Computed:         true,
				Description:      "The region of the network",
				DiffSuppressFunc: utils.IgnoreCaseDiff,
			},
			"cidr_v4": {
				Type:        schema.TypeString,
				Optional:    true,
				Computed:    true,
				Description: "The CIDR block for the network",
			},
			"nameservers_v4": {
				Type:     schema.TypeList,
				Optional: true,
				Elem: &schema.Schema{
					Type: schema.TypeString,
				},
				Computed:    true,
				Description: "List of nameservers for the network",
			},
			"ipv6_enabled": {
				Type:        schema.TypeBool,
				Optional:    true,
				ForceNew:    true,
				Computed:    true,
				Description: "Enable IPv6 on the network. Required for networks that `civo_vpc_subnet` resources are created in. Changing this forces a new network",
			},
			"nameservers_v6": {
				Type:     schema.TypeList,
				Optional: true,
				ForceNew: true,
				Elem: &schema.Schema{
					Type: schema.TypeString,
				},
				Computed:    true,
				Description: "List of IPv6 nameservers for the network. Only used when `ipv6_enabled` is `true`. Changing this forces a new network",
			},
			"cidr_v6": {
				Type:        schema.TypeString,
				Computed:    true,
				Description: "The IPv6 CIDR block assigned to the network when `ipv6_enabled` is `true`",
			},
			// Computed resource
			"name": {
				Type:        schema.TypeString,
				Computed:    true,
				Description: "The name of the network",
			},
			"default": {
				Type:        schema.TypeBool,
				Computed:    true,
				Description: "If the network is default, this will be `true`",
			},
			// VLAN Network
			"vlan_id": {
				Type:        schema.TypeInt,
				Optional:    true,
				Description: "VLAN ID for the network",
			},
			"vlan_cidr_v4": {
				Type:        schema.TypeString,
				Optional:    true,
				Description: "CIDR for VLAN IPv4",
			},
			"vlan_gateway_ip_v4": {
				Type:        schema.TypeString,
				Optional:    true,
				Description: "Gateway IP for VLAN IPv4",
			},
			"vlan_physical_interface": {
				Type:        schema.TypeString,
				Optional:    true,
				Description: "Physical interface for VLAN",
			},
			"vlan_allocation_pool_v4_start": {
				Type:        schema.TypeString,
				Optional:    true,
				Description: "Start of the IPv4 allocation pool for VLAN",
			},
			"vlan_allocation_pool_v4_end": {
				Type:        schema.TypeString,
				Optional:    true,
				Description: "End of the IPv4 allocation pool for VLAN",
			},
		},
		CreateContext: resourceNetworkCreate,
		ReadContext:   resourceNetworkRead,
		UpdateContext: resourceNetworkUpdate,
		DeleteContext: resourceNetworkDelete,
		Timeouts: &schema.ResourceTimeout{
			Create: schema.DefaultTimeout(30 * time.Minute),
			Update: schema.DefaultTimeout(30 * time.Minute),
			Delete: schema.DefaultTimeout(30 * time.Minute),
		},
		Importer: &schema.ResourceImporter{
			StateContext: schema.ImportStatePassthroughContext,
		},
		CustomizeDiff: customizeDiffNetwork,
	}
}

// function to create a new network
func resourceNetworkCreate(ctx context.Context, d *schema.ResourceData, m interface{}) diag.Diagnostics {
	apiClient := m.(*civogo.Client)

	apiClient, err := utils.RegionalClient(apiClient, utils.ResolveRegion(d))
	if err != nil {
		return diag.FromErr(err)
	}

	log.Printf("[INFO] creating the new network %s", d.Get("label").(string))
	vlanConfig := civogo.VLANConnectConfig{
		VlanID:                d.Get("vlan_id").(int),
		PhysicalInterface:     d.Get("vlan_physical_interface").(string),
		CIDRv4:                d.Get("vlan_cidr_v4").(string),
		GatewayIPv4:           d.Get("vlan_gateway_ip_v4").(string),
		AllocationPoolV4Start: d.Get("vlan_allocation_pool_v4_start").(string),
		AllocationPoolV4End:   d.Get("vlan_allocation_pool_v4_end").(string),
	}

	configs := civogo.NetworkConfig{
		Label:         d.Get("label").(string),
		CIDRv4:        d.Get("cidr_v4").(string),
		Region:        apiClient.Region,
		NameserversV4: expandStringList(d.Get("nameservers_v4")),
	}
	setIPv6Config(d, &configs)
	// Only add VLAN configuration if VLAN ID is set
	if vlanConfig.VlanID > 0 {
		configs.VLanConfig = &vlanConfig
	}

	log.Printf("[INFO] Attempting to create the network %s", d.Get("label").(string))
	network, err := apiClient.CreateVPCNetwork(configs)
	if err != nil {
		customErr, parseErr := utils.ParseErrorResponse(err.Error())
		if parseErr == nil {
			err = customErr
		}
		return diag.Errorf("[ERR] failed to create network: %s", err)
	}

	d.SetId(network.ID)
	// Create a default firewall for the network
	log.Printf("[INFO] Creating default firewall for the network %s", d.Get("label").(string))
	err = createDefaultFirewall(apiClient, network.ID, network.Label)
	if err != nil {
		return diag.Errorf("[ERR] failed to create a new firewall for the network %s: %s", d.Get("label").(string), err)
	}
	return resourceNetworkRead(ctx, d, m)
}

// function to read a network
func resourceNetworkRead(_ context.Context, d *schema.ResourceData, m interface{}) diag.Diagnostics {
	apiClient := m.(*civogo.Client)

	apiClient, err := utils.RegionalClient(apiClient, utils.ResolveRegion(d))
	if err != nil {
		return diag.FromErr(err)
	}

	var CurrentNetwork *civogo.Network

	log.Printf("[INFO] retriving the network %s", d.Id())
	resp, err := apiClient.ListVPCNetworks()
	if err != nil {
		return diag.Errorf("[ERR] failed to list the network: %s", err)
	}

	for i := range resp {
		if resp[i].ID == d.Id() {
			CurrentNetwork = &resp[i]
		}
	}

	if CurrentNetwork == nil {
		// Create ends with this read, and the list may not show a network
		// that was just created. Clearing the ID there would leave the
		// network out of state without an error.
		if d.IsNewResource() {
			return diag.Errorf("[ERR] network %s was created but is not listed yet", d.Id())
		}
		log.Printf("[WARN] network %s not found, removing it from state", d.Id())
		d.SetId("")
		return nil
	}

	d.Set("name", CurrentNetwork.Name)
	d.Set("region", apiClient.Region)
	d.Set("label", CurrentNetwork.Label)
	d.Set("default", CurrentNetwork.Default)
	d.Set("cidr_v4", CurrentNetwork.CIDR)
	d.Set("nameservers_v4", CurrentNetwork.NameserversV4)
	d.Set("ipv6_enabled", CurrentNetwork.IPv6Enabled)
	d.Set("cidr_v6", CurrentNetwork.CIDRV6)
	d.Set("nameservers_v6", CurrentNetwork.NameserversV6)

	return nil
}

// function to update the network
func resourceNetworkUpdate(ctx context.Context, d *schema.ResourceData, m interface{}) diag.Diagnostics {
	apiClient := m.(*civogo.Client)

	apiClient, err := utils.RegionalClient(apiClient, utils.ResolveRegion(d))
	if err != nil {
		return diag.FromErr(err)
	}

	if d.HasChange("label") {
		log.Printf("[INFO] updating the network %s", d.Id())
		_, err := apiClient.RenameVPCNetwork(d.Get("label").(string), d.Id())
		if err != nil {
			return diag.Errorf("[ERR] An error occurred while renaming the network %s", d.Id())
		}
	}

	networkConfig := civogo.NetworkConfig{
		Region:        apiClient.Region,
		NameserversV4: expandStringList(d.Get("nameservers_v4")),
	}
	// Send the IPv6 settings again so an update of the IPv4 nameservers does
	// not leave them out of the request.
	setIPv6Config(d, &networkConfig)

	if d.HasChange("nameservers_v4") {
		log.Printf("[INFO] updating the network nameservers %s", d.Id())
		_, err := apiClient.UpdateVPCNetwork(d.Id(), networkConfig)
		if err != nil {
			return diag.Errorf("[ERR] An error occurred while updating the nameservers for the network %s: %s", d.Id(), err)
		}
	}
	return resourceNetworkRead(ctx, d, m)
}

// function to delete a network
func resourceNetworkDelete(ctx context.Context, d *schema.ResourceData, m interface{}) diag.Diagnostics {
	apiClient := m.(*civogo.Client)

	apiClient, err := utils.RegionalClient(apiClient, utils.ResolveRegion(d))
	if err != nil {
		return diag.FromErr(err)
	}

	networkID := d.Id()
	log.Printf("[INFO] Deleting the network %s", networkID)

	deleteStateConf := &retry.StateChangeConf{
		Pending: []string{"deleting", "exists", "in-use"},
		Target:  []string{"deleted"},
		Refresh: func() (interface{}, string, error) {
			// First, try to delete the network
			resp, err := apiClient.DeleteVPCNetwork(networkID)
			if err != nil {
				// An instance, cluster, database or volume on this network is
				// still being torn down; keep polling until it has gone.
				if utils.IsResourceInUseError(err) {
					log.Printf("[INFO] network %s is still in use, retrying: %s", networkID, err)
					return 0, "in-use", nil
				}
				return 0, "", err
			}
			// If delete was successful, start polling
			if resp.Result == "success" {
				// Check if the network still exists
				_, err := apiClient.GetVPCNetwork(networkID)
				if err != nil {
					if errors.Is(err, civogo.DatabaseNetworkNotFoundError) {
						return resp, "deleted", nil
					}
					return nil, "", err
				}
				return resp, "deleting", nil
			}

			return resp, "exists", nil
		},
		Timeout:        60 * time.Minute,
		Delay:          5 * time.Second,
		MinTimeout:     3 * time.Second,
		NotFoundChecks: 10,
	}

	_, err = deleteStateConf.WaitForStateContext(ctx)
	if err != nil {
		return diag.Errorf("error waiting for network (%s) to be deleted: %s", networkID, err)
	}

	return nil
}

// setIPv6Config adds the IPv6 settings to a network request. ipv6_enabled is
// only sent when it is true, so networks that do not use IPv6 keep sending the
// same request as before.
func setIPv6Config(d *schema.ResourceData, config *civogo.NetworkConfig) {
	if enabled, ok := d.Get("ipv6_enabled").(bool); ok && enabled {
		config.IPv6Enabled = &enabled
		config.NameserversV6 = expandStringList(d.Get("nameservers_v6"))
	}
}

func expandStringList(input interface{}) []string {
	var result []string

	if inputList, ok := input.([]interface{}); ok {
		for _, item := range inputList {
			if str, ok := item.(string); ok {
				result = append(result, str)
			}
		}
	}
	return result
}

func customizeDiffNetwork(ctx context.Context, d *schema.ResourceDiff, meta interface{}) error {
	if d.Id() != "" && d.HasChange("cidr_v4") {
		return fmt.Errorf("the 'cidr_v4' field is immutable")
	}
	// nameservers_v6 is only sent to the API when ipv6_enabled is true. If it
	// is set without IPv6, the nameservers are dropped, the read stores an
	// empty list, and every following plan would want to replace the network.
	if ns, ok := d.Get("nameservers_v6").([]interface{}); ok && len(ns) > 0 {
		if enabled, _ := d.Get("ipv6_enabled").(bool); !enabled {
			return fmt.Errorf("'nameservers_v6' can only be set when 'ipv6_enabled' is true")
		}
	}
	return nil
}

// createDefaultFirewall function to create a default firewall
func createDefaultFirewall(apiClient *civogo.Client, networkID string, networkName string) error {

	firewallConfig := civogo.FirewallConfig{
		Name:      fmt.Sprintf("%s-default", networkName),
		NetworkID: networkID,
		Region:    apiClient.Region,
	}

	// Create the default firewall
	_, err := apiClient.NewVPCFirewall(&firewallConfig)
	if err != nil {
		return err
	}
	return nil
}
