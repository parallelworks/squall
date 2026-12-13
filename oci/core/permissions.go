package core

// permissions are the OCI permissions each call needs, by fault method name,
// as OCI's policy reference lists them for Core Services.
var permissions = map[string][]string{
	"core.instances.launch":         {"INSTANCE_CREATE", "IMAGE_READ", "VNIC_CREATE", "VNIC_ATTACH", "SUBNET_ATTACH"},
	"core.instances.get":            {"INSTANCE_READ"},
	"core.instances.list":           {"INSTANCE_INSPECT"},
	"core.instances.action":         {"INSTANCE_POWER_ACTIONS"},
	"core.instances.terminate":      {"INSTANCE_DELETE", "VNIC_DELETE", "SUBNET_DETACH"},
	"core.vnicAttachments.list":     {"VNIC_ATTACHMENT_READ"},
	"core.vnics.get":                {"VNIC_READ"},
	"core.privateIps.get":           {"PRIVATE_IP_READ"},
	"core.publicIps.get":            {"PUBLIC_IP_READ"},
	"core.publicIps.update":         {"PUBLIC_IP_UPDATE"},
	"core.vcns.create":              {"VCN_CREATE"},
	"core.vcns.get":                 {"VCN_READ"},
	"core.vcns.list":                {"VCN_READ"},
	"core.vcns.delete":              {"VCN_DELETE"},
	"core.subnets.create":           {"SUBNET_CREATE", "VCN_ATTACH", "ROUTE_TABLE_ATTACH", "SECURITY_LIST_ATTACH", "DHCP_ATTACH"},
	"core.subnets.get":              {"SUBNET_READ"},
	"core.subnets.list":             {"SUBNET_READ"},
	"core.subnets.delete":           {"SUBNET_DELETE", "VCN_DETACH", "ROUTE_TABLE_DETACH", "SECURITY_LIST_DETACH", "DHCP_DETACH"},
	"core.internetGateways.create":  {"INTERNET_GATEWAY_CREATE", "VCN_ATTACH"},
	"core.internetGateways.get":     {"INTERNET_GATEWAY_READ"},
	"core.internetGateways.list":    {"INTERNET_GATEWAY_READ"},
	"core.internetGateways.delete":  {"INTERNET_GATEWAY_DELETE", "VCN_DETACH"},
	"core.natGateways.create":       {"NAT_GATEWAY_CREATE", "VCN_ATTACH"},
	"core.natGateways.get":          {"NAT_GATEWAY_READ"},
	"core.natGateways.list":         {"NAT_GATEWAY_READ"},
	"core.natGateways.delete":       {"NAT_GATEWAY_DELETE", "VCN_DETACH"},
	"core.routeTables.create":       {"ROUTE_TABLE_CREATE", "VCN_ATTACH"},
	"core.routeTables.get":          {"ROUTE_TABLE_READ"},
	"core.routeTables.list":         {"ROUTE_TABLE_READ"},
	"core.routeTables.delete":       {"ROUTE_TABLE_DELETE", "VCN_DETACH"},
	"core.securityLists.create":     {"SECURITY_LIST_CREATE", "VCN_ATTACH"},
	"core.securityLists.get":        {"SECURITY_LIST_READ"},
	"core.securityLists.list":       {"SECURITY_LIST_READ"},
	"core.securityLists.update":     {"SECURITY_LIST_UPDATE"},
	"core.securityLists.delete":     {"SECURITY_LIST_DELETE", "VCN_DETACH"},
	"core.dhcps.get":                {"DHCP_READ"},
	"core.dhcps.update":             {"DHCP_UPDATE"},
	"core.volumes.create":           {"VOLUME_CREATE"},
	"core.volumes.get":              {"VOLUME_INSPECT"},
	"core.volumes.list":             {"VOLUME_INSPECT"},
	"core.volumes.update":           {"VOLUME_UPDATE"},
	"core.volumes.delete":           {"VOLUME_DELETE"},
	"core.bootVolumes.get":          {"VOLUME_INSPECT"},
	"core.bootVolumes.list":         {"VOLUME_INSPECT"},
	"core.bootVolumes.update":       {"VOLUME_UPDATE"},
	"core.bootVolumes.delete":       {"VOLUME_DELETE"},
	"core.volumeBackups.create":     {"VOLUME_BACKUP_CREATE", "VOLUME_WRITE"},
	"core.volumeBackups.get":        {"VOLUME_BACKUP_INSPECT", "VOLUME_INSPECT"},
	"core.volumeBackups.list":       {"VOLUME_BACKUP_INSPECT", "VOLUME_INSPECT"},
	"core.volumeBackups.update":     {"VOLUME_BACKUP_UPDATE", "VOLUME_INSPECT"},
	"core.volumeBackups.delete":     {"VOLUME_BACKUP_DELETE", "VOLUME_INSPECT"},
	"core.bootVolumeBackups.create": {"BOOT_VOLUME_BACKUP_CREATE", "VOLUME_WRITE"},
	"core.bootVolumeBackups.get":    {"BOOT_VOLUME_BACKUP_INSPECT", "VOLUME_INSPECT"},
	"core.bootVolumeBackups.list":   {"BOOT_VOLUME_BACKUP_INSPECT", "VOLUME_INSPECT"},
	"core.bootVolumeBackups.update": {"BOOT_VOLUME_BACKUP_UPDATE", "VOLUME_INSPECT"},
	"core.bootVolumeBackups.delete": {"BOOT_VOLUME_BACKUP_DELETE", "VOLUME_INSPECT"},
}

// gatewayAttach is the permission a route rule that targets a gateway of
// the kind in the target's OCID adds.
var gatewayAttach = map[string]string{
	"internetgateway": "INTERNET_GATEWAY_ATTACH",
	"natgateway":      "NAT_GATEWAY_ATTACH",
}

func need(method string, extra ...string) []string {
	return append(append([]string(nil), permissions[method]...), extra...)
}
