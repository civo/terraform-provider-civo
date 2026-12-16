package kubernetes

import (
	"context"
	"errors"
	"fmt"
	"log"
	"regexp"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/retry"

	"github.com/civo/civogo"
	"github.com/civo/terraform-provider-civo/internal/utils"
	"github.com/hashicorp/terraform-plugin-sdk/v2/diag"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/resource"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/validation"
	corev1 "k8s.io/api/core/v1"
)

// ResourceKubernetesCluster function returns a schema.Resource that represents a Kubernetes cluster.
// This can be used to create, read, update, and delete operations for a Kubernetes cluster in the infrastructure.
func ResourceKubernetesCluster() *schema.Resource {
	return &schema.Resource{
		Description: "Provides a Civo Kubernetes cluster resource. This can be used to create, delete, and modify clusters.",
		Schema: map[string]*schema.Schema{
			"name": {
				Type:         schema.TypeString,
				Optional:     true,
				Computed:     true,
				Description:  "Name for your cluster, must be unique within your account",
				ValidateFunc: utils.ValidateNameSize,
			},
			"region": {
				Type:             schema.TypeString,
				Optional:         true,
				Computed:         true,
				Description:      "The region for the cluster, if not declare we use the region in declared in the provider",
				DiffSuppressFunc: utils.IgnoreCaseDiff,
			},
			"network_id": {
				Type:         schema.TypeString,
				Optional:     true,
				Computed:     true,
				ValidateFunc: utils.ValidateUUID,
				Description:  "The network for the cluster, if not declare we use the default one",
			},
			"num_target_nodes": {
				Type:         schema.TypeInt,
				Optional:     true,
				Computed:     true,
				Deprecated:   "This field will be deprecated in the next major release, please use the 'pools' field instead",
				Description:  "The number of instances to create (optional, the default at the time of writing is 3)",
				ValidateFunc: validation.IntAtLeast(1),
			},
			"target_nodes_size": {
				Type:        schema.TypeString,
				Optional:    true,
				Computed:    true,
				Deprecated:  "This field will be deprecated in the next major release, please use the 'pools' field instead",
				Description: "The size of each node (optional, the default is currently g4s.kube.medium)",
			},
			"kubernetes_version": {
				Type:        schema.TypeString,
				Optional:    true,
				Computed:    true,
				Description: "The version of k3s to install (optional, the default is currently the latest stable available)",
			},
			"cni": {
				Type:         schema.TypeString,
				Optional:     true,
				Computed:     true,
				Description:  "The cni for the k3s to install (the default is `flannel`) valid options are `cilium` or `flannel`",
				ValidateFunc: utils.ValidateCNIName,
			},
			"volume_type": {
				Type:        schema.TypeString,
				Optional:    true,
				Description: "The volume type used for the kubernetes nodes",
			},
			"tags": {
				Type:        schema.TypeString,
				Optional:    true,
				Description: "Space separated list of tags, to be used freely as required",
			},
			"applications": {
				Type:     schema.TypeString,
				Optional: true,
				Description: strings.Join([]string{
					"Comma separated list of applications to install.",
					"Spaces within application names are fine, but shouldn't be either side of the comma.",
					"Application names are case-sensitive; the available applications can be listed with the Civo CLI:",
					"'civo kubernetes applications ls'.",
					"If you want to remove a default installed application, prefix it with a '-', e.g. -Traefik.",
					"For application that supports plans, you can use 'app_name:app_plan' format e.g. 'Linkerd:Linkerd & Jaeger' or 'MariaDB:5GB'.",
				}, " "),
			},
			"firewall_id": {
				Type:         schema.TypeString,
				Required:     true,
				ValidateFunc: utils.ValidateUUID,
				Description:  "The existing firewall ID to use for this cluster",
			},
			"cluster_type": {
				Type:             schema.TypeString,
				Optional:         true,
				Computed:         true,
				Description:      "The type of cluster to create, valid options are `k3s` or `talos` the default is `k3s`",
				ValidateDiagFunc: utils.ValidateClusterType,
			},
			// Computed resource
			"installed_applications": applicationSchema(),
			"pools": {
				Type:     schema.TypeList,
				Required: true,
				MinItems: 1,
				MaxItems: 1,
				Elem: &schema.Resource{
					Schema: nodePoolSchema(false),
				},
			},
			"status": {
				Type:        schema.TypeString,
				Computed:    true,
				Description: "Status of the cluster",
			},
			"ready": {
				Type:        schema.TypeBool,
				Computed:    true,
				Description: "When cluster is ready, this will return `true`",
			},
			"kubeconfig": {
				Type:        schema.TypeString,
				Computed:    true,
				Sensitive:   true,
				Description: "The kubeconfig of the cluster",
			},
			"write_kubeconfig": {
				Type:             schema.TypeBool,
				Optional:         true,
				Default:          false,
				Description:      "Whether to write the kubeconfig to state",
				ValidateDiagFunc: utils.ValidateProviderVersion,
			},
			"api_endpoint": {
				Type:        schema.TypeString,
				Computed:    true,
				Description: "The API server endpoint of the cluster",
			},
			"master_ip": {
				Type:        schema.TypeString,
				Computed:    true,
				Description: "The IP address of the master node",
			},
			"dns_entry": {
				Type:        schema.TypeString,
				Computed:    true,
				Description: "The DNS name of the cluster",
			},
			"created_at": {
				Type:        schema.TypeString,
				Computed:    true,
				Description: "The timestamp when the cluster was created",
			},
		},
		CreateContext: resourceKubernetesClusterCreate,
		ReadContext:   resourceKubernetesClusterRead,
		UpdateContext: resourceKubernetesClusterUpdate,
		DeleteContext: resourceKubernetesClusterDelete,
		Importer: &schema.ResourceImporter{
			StateContext: schema.ImportStatePassthroughContext,
		},
		Timeouts: &schema.ResourceTimeout{
			Create: schema.DefaultTimeout(30 * time.Minute),
			Update: schema.DefaultTimeout(30 * time.Minute),
			Delete: schema.DefaultTimeout(30 * time.Minute),
		},
		CustomizeDiff: customizeDiffKubernetesCluster,
	}
}

// schema for the application in the cluster
func applicationSchema() *schema.Schema {
	return &schema.Schema{
		Type:     schema.TypeList,
		Computed: true,
		Elem: &schema.Resource{
			Schema: map[string]*schema.Schema{
				"application": {
					Type:        schema.TypeString,
					Computed:    true,
					Description: "Name of application",
				},
				"version": {
					Type:        schema.TypeString,
					Computed:    true,
					Description: "Version of application",
				},
				"installed": {
					Type:        schema.TypeBool,
					Computed:    true,
					Description: "Application installation status (`true` if installed)",
				},
				"category": {
					Type:        schema.TypeString,
					Computed:    true,
					Description: "Category of the application",
				},
			},
		},
	}
}

// function to create a new cluster
func resourceKubernetesClusterCreate(ctx context.Context, d *schema.ResourceData, m interface{}) diag.Diagnostics {
	apiClient := m.(*civogo.Client)

	apiClient, err := utils.RegionalClient(apiClient, utils.ResolveRegion(d, utils.NetworkRef("network_id"), utils.FirewallRef("firewall_id")))
	if err != nil {
		return diag.FromErr(err)
	}

	log.Printf("[INFO] configuring a new kubernetes cluster %s", d.Get("name").(string))

	config := &civogo.KubernetesClusterConfig{
		Region:      apiClient.Region,
		NodeDestroy: "",
	}

	if name, ok := d.GetOk("name"); ok {
		config.Name = name.(string)
	} else {
		config.Name = utils.RandomName()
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

	if attr, ok := d.GetOk("cluster_type"); ok {
		config.ClusterType = attr.(string)
	}

	if attr, ok := d.GetOk("kubernetes_version"); ok {
		config.KubernetesVersion = attr.(string)
	}

	if attr, ok := d.GetOk("tags"); ok {
		config.Tags = attr.(string)
	} else {
		config.Tags = ""
	}

	if attr, ok := d.GetOk("cni"); ok {
		config.CNIPlugin = attr.(string)
	}

	if attr, ok := d.GetOk("applications"); ok {
		if utils.CheckAPPName(attr.(string), apiClient) {
			config.Applications = attr.(string)
		} else {
			return diag.Errorf("[ERR] the app that tries to install is not valid: %s", attr.(string))
		}
	} else {
		config.Applications = ""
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

		config.InstanceFirewall = firewallID
	}

	pools := expandNodePools(d.Get("pools").([]interface{}))
	config.Pools = pools

	log.Printf("[INFO] creating a new kubernetes cluster %s", d.Get("name").(string))
	log.Printf("[INFO] kubernertes config %+v", config)
	resp, err := apiClient.NewKubernetesClusters(config)
	if err != nil {
		// quota errors introduce new line after each missing quota, causing formatting issues:
		return diag.Errorf("[ERR] failed to create the kubernetes cluster: %s", strings.ReplaceAll(err.Error(), "\n", " "))
	}

	d.SetId(resp.ID)

	createStateConf := &resource.StateChangeConf{
		Pending: []string{"BUILDING", "AVAILABLE", "UPGRADING", "SCALING"},
		Target:  []string{"ACTIVE"},
		Refresh: func() (interface{}, string, error) {
			resp, err := apiClient.GetKubernetesCluster(d.Id())
			if err != nil {
				return 0, "", err
			}
			return resp, resp.Status, nil
		},
		Timeout:        60 * time.Minute,
		Delay:          3 * time.Second,
		MinTimeout:     3 * time.Second,
		NotFoundChecks: 10,
	}
	_, err = createStateConf.WaitForStateContext(context.Background())
	if err != nil {
		return diag.Errorf("error waiting for cluster (%s) to be created: %s", d.Id(), err)
	}

	// Workaround: Civo API currently ignores labels and taints on the initial cluster creation.
	// If the user requested them, we must explicitly update the cluster to apply them.
	if len(pools) > 0 && (len(pools[0].Labels) > 0 || len(pools[0].Taints) > 0) {
		kubernetesCluster, err := apiClient.GetKubernetesCluster(d.Id())
		if err != nil {
			return diag.Errorf("[ERR] failed to find the kubernetes cluster: %s", err)
		}

		var defaultPoolID string
		if len(kubernetesCluster.Pools) > 0 {
			defaultPoolID = kubernetesCluster.Pools[0].ID
		} else if len(kubernetesCluster.RequiredPools) > 0 {
			defaultPoolID = kubernetesCluster.RequiredPools[0].ID
		}

		if defaultPoolID != "" {
			poolUpdate := &kubernetesClusterPoolUpdatePayload{
				Region: apiClient.Region,
			}
			if pools[0].Labels != nil {
				poolUpdate.Labels = &pools[0].Labels
			}
			if pools[0].Taints != nil {
				poolUpdate.Taints = &pools[0].Taints
			}
			_, err = updateKubernetesClusterPoolHelper(apiClient, d.Id(), defaultPoolID, poolUpdate)
			if err != nil {
				return diag.Errorf("[ERR] failed to apply labels/taints to new kubernetes cluster: %s", err)
			}
			err = waitForPoolLabelsAndTaints(ctx, apiClient, d.Id(), defaultPoolID, pools[0].Labels, pools[0].Taints, d.Timeout(schema.TimeoutCreate))
			if err != nil {
				return diag.Errorf("[ERR] failed to verify labels/taints applied to new kubernetes cluster: %s", err)
			}
		}
	}

	return resourceKubernetesClusterRead(ctx, d, m)
}

// function to read the kubernetes cluster
func resourceKubernetesClusterRead(_ context.Context, d *schema.ResourceData, m interface{}) diag.Diagnostics {
	apiClient := m.(*civogo.Client)

	apiClient, err := utils.RegionalClient(apiClient, utils.ResolveRegion(d))
	if err != nil {
		return diag.FromErr(err)
	}

	log.Printf("[INFO] retrieving the kubernetes cluster %s", d.Id())
	resp, err := apiClient.GetKubernetesCluster(d.Id())
	if err != nil {
		// civogo returns a nil cluster for every error, so only a 404 may drop
		// the cluster from state. A 5xx, timeout or rate limit must fail the
		// refresh, or the next plan tries to create the cluster again.
		if errors.Is(err, civogo.DatabaseKubernetesClusterNotFoundError) {
			log.Printf("[WARN] kubernetes cluster %s not found, removing it from state", d.Id())
			d.SetId("")
			return nil
		}
		return diag.Errorf("[ERR] failed to find the kubernetes cluster: %s", err)
	}

	d.Set("name", resp.Name)
	d.Set("region", apiClient.Region)
	d.Set("network_id", resp.NetworkID)
	d.Set("num_target_nodes", resp.NumTargetNode)
	d.Set("target_nodes_size", resp.TargetNodeSize)
	d.Set("kubernetes_version", resp.KubernetesVersion)
	d.Set("cluster_type", resp.ClusterType)
	d.Set("cni", resp.CNIPlugin)
	d.Set("tags", strings.Join(resp.Tags, " ")) // space separated tags
	d.Set("status", resp.Status)
	d.Set("ready", resp.Ready)
	// d.Set("kubeconfig", resp.KubeConfig)
	d.Set("api_endpoint", resp.APIEndPoint)
	d.Set("master_ip", resp.MasterIP)
	d.Set("dns_entry", resp.DNSEntry)
	// d.Set("built_at", resp.BuiltAt.UTC().String())
	d.Set("created_at", resp.CreatedAt.UTC().String())
	d.Set("firewall_id", resp.FirewallID)

	writeKubeconfig := d.Get("write_kubeconfig").(bool)
	if writeKubeconfig {
		d.Set("kubeconfig", resp.KubeConfig)
	} else {
		d.Set("kubeconfig", nil)
	}

	if err := d.Set("pools", flattenNodePool(resp)); err != nil {
		return diag.Errorf("[ERR] error retrieving the pool for kubernetes cluster error: %#v", err)
	}

	if err := d.Set("installed_applications", flattenInstalledApplication(resp.InstalledApplications)); err != nil {
		return diag.Errorf("[ERR] error retrieving the installed application for kubernetes cluster error: %#v", err)
	}

	return nil
}

// function to update the kubernetes cluster
func resourceKubernetesClusterUpdate(ctx context.Context, d *schema.ResourceData, m interface{}) diag.Diagnostics {
	apiClient := m.(*civogo.Client)

	apiClient, err := utils.RegionalClient(apiClient, utils.ResolveRegion(d))
	if err != nil {
		return diag.FromErr(err)
	}

	config := &civogo.KubernetesClusterConfig{}
	hasClusterUpdate := false

	if d.HasChange("network_id") {
		return diag.Errorf("[ERR] Network change (%q) for existing cluster is not available at this moment", "network_id")
	}

	if d.HasChange("firewall_id") {
		config.FirewallID = d.Get("firewall_id").(string)
		config.Region = apiClient.Region
		hasClusterUpdate = true
	}

	if d.HasChange("kubernetes_version") {
		config.KubernetesVersion = d.Get("kubernetes_version").(string)
		config.Region = apiClient.Region
		hasClusterUpdate = true
	}

	if d.HasChange("applications") {
		config.Applications = d.Get("applications").(string)
		config.Region = apiClient.Region
		hasClusterUpdate = true
	}

	if d.HasChange("name") {
		config.Name = d.Get("name").(string)
		config.Region = apiClient.Region
		hasClusterUpdate = true
	}

	if d.HasChange("tags") {
		config.Tags = d.Get("tags").(string)
		hasClusterUpdate = true
	}

	if d.HasChange("write_kubeconfig") {
		writeKubeconfig := d.Get("write_kubeconfig").(bool)
		if writeKubeconfig {
			resp, err := apiClient.GetKubernetesCluster(d.Id())
			if err != nil {
				return diag.Errorf("[ERR] failed to get kubernetes cluster: %s", err)
			}
			d.Set("kubeconfig", resp.KubeConfig)
		} else {
			d.Set("kubeconfig", nil)
		}
	}

	if hasClusterUpdate {
		log.Printf("[INFO] updating the kubernetes cluster %s", d.Id())
		_, err := apiClient.UpdateKubernetesCluster(d.Id(), config)
		if err != nil {
			return diag.Errorf("[ERR] failed to update kubernetes cluster: %s", err)
		}

		err = waitForClusterActive(ctx, apiClient, d.Id(), d.Timeout(schema.TimeoutUpdate))
		if err != nil {
			return diag.Errorf("Error waiting for Kubernetes cluster update: %s", err)
		}
	}

	if d.HasChange("pools") {
		old, new := d.GetChange("pools")
		oldPool := old.([]interface{})[0].(map[string]interface{})
		newPool := new.([]interface{})[0].(map[string]interface{})

		// if the size is different, then return and error as we can't change the size of a pool
		if oldPool["size"].(string) != newPool["size"].(string) {
			return diag.Errorf("[ERR] Size change (%q) for existing cluster is not available at this moment", "size")
		}

		kubernetesCluster, err := apiClient.FindKubernetesCluster(d.Id())
		if err != nil {
			return diag.Errorf("[ERR] failed to find the kubernetes cluster: %s", err)
		}

		targetNodePool := ""
		for _, v := range kubernetesCluster.Pools {
			if targetNodePool == "" && v.ID == newPool["label"].(string) {
				targetNodePool = v.ID
			}
		}
		if targetNodePool == "" {
			for _, v := range kubernetesCluster.RequiredPools {
				if v.ID == newPool["label"].(string) {
					targetNodePool = v.ID
					break
				}
			}
		}
		if targetNodePool == "" {
			if len(kubernetesCluster.Pools) > 0 {
				targetNodePool = kubernetesCluster.Pools[0].ID
			} else if len(kubernetesCluster.RequiredPools) > 0 {
				targetNodePool = kubernetesCluster.RequiredPools[0].ID
			}
		}

		// Extract labels from new desired state
		var newLabels map[string]string
		hasLabels := false
		if rawLabels, ok := newPool["labels"].(map[string]interface{}); ok && rawLabels != nil && len(rawLabels) > 0 {
			hasLabels = true
			newLabels = make(map[string]string, len(rawLabels))
			for k, v := range rawLabels {
				if strVal, ok := v.(string); ok {
					newLabels[k] = strVal
				}
			}
		}

		// If newLabels is nil/unset, but oldPool had labels, it means the user removed them.
		// In this case, we want to explicitly clear them on the node pool.
		if !hasLabels {
			if oldLabels, ok := oldPool["labels"].(map[string]interface{}); ok && len(oldLabels) > 0 {
				newLabels = make(map[string]string)
			}
		}

		// Extract taints from new desired state
		var newTaints []corev1.Taint
		hasTaints := false
		if taintSet, ok := newPool["taint"].(*schema.Set); ok && taintSet != nil && taintSet.Len() > 0 {
			hasTaints = true
			newTaints = make([]corev1.Taint, 0, taintSet.Len())
			for _, taintInterface := range taintSet.List() {
				taintMap := taintInterface.(map[string]interface{})
				newTaints = append(newTaints, corev1.Taint{
					Key:    taintMap["key"].(string),
					Value:  taintMap["value"].(string),
					Effect: corev1.TaintEffect(taintMap["effect"].(string)),
				})
			}
		}

		if !hasTaints {
			if oldTaints, ok := oldPool["taint"].(*schema.Set); ok && oldTaints != nil && oldTaints.Len() > 0 {
				newTaints = make([]corev1.Taint, 0)
			}
		}

		poolUpdate := &kubernetesClusterPoolUpdatePayload{
			Region: apiClient.Region,
		}
		if newLabels != nil {
			poolUpdate.Labels = &newLabels
		}
		if newTaints != nil {
			poolUpdate.Taints = &newTaints
		}

		newCount := newPool["node_count"].(int)
		poolUpdate.Count = &newCount

		log.Printf("[INFO] updating the kubernetes cluster pool %s", targetNodePool)
		_, err = updateKubernetesClusterPoolHelper(apiClient, d.Id(), targetNodePool, poolUpdate)
		if err != nil {
			return diag.Errorf("[ERR] failed to update kubernetes cluster pool: %s", err)
		}

		err = waitForPoolLabelsAndTaints(ctx, apiClient, d.Id(), targetNodePool, newLabels, newTaints, d.Timeout(schema.TimeoutUpdate))
		if err != nil {
			return diag.Errorf("Error waiting for Kubernetes node pool update: %s", err)
		}
	}

	return resourceKubernetesClusterRead(ctx, d, m)
}

func waitForClusterActive(ctx context.Context, apiClient *civogo.Client, clusterID string, timeout time.Duration) error {
	stateConf := &resource.StateChangeConf{
		Pending: []string{"BUILDING", "AVAILABLE", "UPGRADING", "SCALING"},
		Target:  []string{"ACTIVE"},
		Refresh: func() (interface{}, string, error) {
			resp, err := apiClient.GetKubernetesCluster(clusterID)
			if err != nil {
				return 0, "", err
			}
			return resp, resp.Status, nil
		},
		Timeout:        timeout,
		Delay:          3 * time.Second,
		MinTimeout:     3 * time.Second,
		NotFoundChecks: 10,
	}
	_, err := stateConf.WaitForStateContext(ctx)
	return err
}

// function to delete the kubernetes cluster
func resourceKubernetesClusterDelete(ctx context.Context, d *schema.ResourceData, m interface{}) diag.Diagnostics {
	apiClient := m.(*civogo.Client)

	apiClient, err := utils.RegionalClient(apiClient, utils.ResolveRegion(d))
	if err != nil {
		return diag.FromErr(err)
	}

	log.Printf("[INFO] deleting the kubernetes cluster %s", d.Id())
	_, err = apiClient.DeleteKubernetesCluster(d.Id())
	if err != nil {
		return diag.Errorf("[INFO] an error occurred while trying to delete the kubernetes cluster %s", err)
	}

	// Wait for the cluster to be completely deleted. Any status other than
	// "gone" counts as pending: enumerating the intermediate ones would fail
	// the destroy on an unexpected state and leave the network and firewall
	// the cluster references behind.
	deleteStateConf := &retry.StateChangeConf{
		Pending: []string{"exists"},
		Target:  []string{"deleted"},
		Refresh: func() (interface{}, string, error) {
			resp, err := apiClient.GetKubernetesCluster(d.Id())
			if err != nil {
				if errors.Is(err, civogo.DatabaseKubernetesClusterNotFoundError) {
					return 0, "deleted", nil
				}
				return 0, "", err
			}
			return resp, "exists", nil
		},
		Timeout:        60 * time.Minute,
		Delay:          10 * time.Second,
		MinTimeout:     5 * time.Second,
		NotFoundChecks: 10,
	}
	_, err = deleteStateConf.WaitForStateContext(ctx)
	if err != nil {
		return diag.Errorf("error waiting for kubernetes cluster (%s) to be deleted: %s", d.Id(), err)
	}

	return nil
}

func customizeDiffKubernetesCluster(ctx context.Context, d *schema.ResourceDiff, meta interface{}) error {

	// Check if cluster type is talos and CNI is cilium
	if clusterType, ok := d.GetOk("cluster_type"); ok && clusterType.(string) == "talos" {
		if cni, ok := d.GetOk("cni"); ok && cni.(string) == "cilium" {
			return fmt.Errorf("cilium CNI is not supported with Talos cluster type. Please use flannel CNI instead")
		}
	}

	// Check if kubernetes version string is correct
	if kubeVersion, ok := d.GetOk("kubernetes_version"); ok {
		version := kubeVersion.(string)
		var k3sVersionRegex = regexp.MustCompile(`^v?(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)-k3s\d(?:-gpu(?:-[a-zA-Z0-9]+)?)?$`)
		var talosVersionRegex = regexp.MustCompile(`^talos-v(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)$`)

		clusterType := "k3s" // Default
		attr, ok := d.GetOk("cluster_type")
		if ok {
			clusterType = attr.(string)
		}

		availableVersions, err := getKubernetesVersions(meta, nil)
		if err != nil {
			return fmt.Errorf("failed to get available Kubernetes versions: %w", err)
		}

		var stableVersions []string
		var developmentVersions []string

		for _, v := range availableVersions {
			kv := v.(civogo.KubernetesVersion)
			if kv.ClusterType == clusterType {
				switch kv.Type {
				case "stable":
					stableVersions = append(stableVersions, kv.Label)
				case "development":
					developmentVersions = append(developmentVersions, kv.Label)
				}
			}
		}

		isValidVersion := false
		switch clusterType {
		case "k3s":
			isValidVersion = k3sVersionRegex.MatchString(version)
			if !isValidVersion {
				return fmt.Errorf("invalid Kubernetes version format: '%s' for cluster type '%s'.\n\n"+
					"Please ensure your version matches the expected format, e.g., 'X.Y.Z-k3s1'.\n\n"+
					"Available versions for '%s':\n- Stable: %v\n- Development: %v",
					version, clusterType, clusterType, stableVersions, developmentVersions)
			}
		case "talos":
			isValidVersion = talosVersionRegex.MatchString(version)
			if !isValidVersion {
				return fmt.Errorf("invalid Kubernetes version format: '%s' for cluster type '%s'.\n\n"+
					"Please ensure your version matches the expected format, e.g., 'talos-vX.Y.Z'.\n\n"+
					"Available versions for '%s':\n- Stable: %v\n- Development: %v",
					version, clusterType, clusterType, stableVersions, developmentVersions)
			}
		}
	}

	if d.Id() != "" {
		if d.HasChange("write_kubeconfig") {
			err := d.SetNewComputed("kubeconfig")
			if err != nil {
				return err
			}
		}

		if d.HasChange("applications") {
			return fmt.Errorf("the 'applications' field is immutable")
		}
		if d.HasChange("cluster_type") {
			return fmt.Errorf("the 'cluster_type' field is immutable")
		}
		if d.HasChange("cni") {
			return fmt.Errorf("the 'cni' field is immutable")
		}
	}
	return nil
}

func waitForPoolLabelsAndTaints(ctx context.Context, apiClient *civogo.Client, clusterID, poolID string, expectedLabels map[string]string, expectedTaints []corev1.Taint, timeout time.Duration) error {
	stateConf := &resource.StateChangeConf{
		Pending: []string{"PENDING"},
		Target:  []string{"READY"},
		Refresh: func() (interface{}, string, error) {
			cluster, err := apiClient.GetKubernetesCluster(clusterID)
			if err != nil {
				return nil, "PENDING", err
			}

			// Find the target pool in RequiredPools or Pools
			var rawLabels map[string]string
			var taints []corev1.Taint
			found := false

			for _, p := range cluster.RequiredPools {
				if p.ID == poolID {
					rawLabels = p.Labels
					taints = p.Taints
					found = true
					break
				}
			}

			if !found {
				for _, p := range cluster.Pools {
					if p.ID == poolID {
						rawLabels = p.Labels
						taints = p.Taints
						found = true
						break
					}
				}
			}

			if !found {
				return cluster, "PENDING", nil
			}

			// Filter out Civo/k3s-managed labels to avoid infinite spin
			labels := filterUserLabels(rawLabels)

			// Check if labels match (only if expectedLabels is not nil)
			if expectedLabels != nil {
				for k, v := range expectedLabels {
					if lv, ok := labels[k]; !ok || lv != v {
						return cluster, "PENDING", nil
					}
				}
				// If expectedLabels is explicitly empty but we wanted to clear them, check if labels is empty
				if len(expectedLabels) == 0 && len(labels) > 0 {
					return cluster, "PENDING", nil
				}
			}

			// Check if taints match (only if expectedTaints is not nil)
			if expectedTaints != nil {
				if len(expectedTaints) != len(taints) {
					return cluster, "PENDING", nil
				}
				for _, et := range expectedTaints {
					tFound := false
					for _, t := range taints {
						if t.Key == et.Key && t.Value == et.Value && t.Effect == et.Effect {
							tFound = true
							break
						}
					}
					if !tFound {
						return cluster, "PENDING", nil
					}
				}
			}

			return cluster, "READY", nil
		},
		Timeout:        timeout,
		Delay:          5 * time.Second,
		MinTimeout:     5 * time.Second,
		NotFoundChecks: 10,
	}
	_, err := stateConf.WaitForStateContext(ctx)
	return err
}
