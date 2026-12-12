package identity

// permissions are the OCI permissions each call needs, by fault method name.
var permissions = map[string][]string{
	"identity.availabilityDomains.list": nil,
	"identity.tagNamespaces.list":       {"TAG_NAMESPACE_INSPECT"},
	"identity.tagNamespaces.get":        {"TAG_NAMESPACE_READ"},
	"identity.tags.list":                {"TAG_NAMESPACE_INSPECT"},
}

func need(method string) []string { return permissions[method] }
