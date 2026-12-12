package filestorage

// permissions are the OCI permissions each call needs, by fault method name,
// as OCI's policy reference lists them for File Storage.
var permissions = map[string][]string{
	"filestorage.fileSystems.create":  {"FILE_SYSTEM_CREATE"},
	"filestorage.fileSystems.get":     {"FILE_SYSTEM_READ"},
	"filestorage.fileSystems.list":    {"FILE_SYSTEM_INSPECT"},
	"filestorage.fileSystems.delete":  {"FILE_SYSTEM_DELETE"},
	"filestorage.mountTargets.create": {"MOUNT_TARGET_CREATE", "VNIC_CREATE", "SUBNET_ATTACH"},
	"filestorage.mountTargets.get":    {"MOUNT_TARGET_READ"},
	"filestorage.mountTargets.list":   {"MOUNT_TARGET_INSPECT"},
	"filestorage.mountTargets.update": {"MOUNT_TARGET_UPDATE"},
	"filestorage.mountTargets.delete": {"MOUNT_TARGET_DELETE", "VNIC_DELETE", "SUBNET_DETACH"},
	"filestorage.exports.create":      {"EXPORT_SET_UPDATE", "FILE_SYSTEM_NFSv3_EXPORT"},
	"filestorage.exports.get":         {"EXPORT_SET_READ"},
	"filestorage.exports.list":        {"EXPORT_SET_INSPECT"},
	"filestorage.exports.delete":      {"EXPORT_SET_UPDATE", "FILE_SYSTEM_NFSv3_UNEXPORT"},
}

func need(method string) []string { return permissions[method] }
