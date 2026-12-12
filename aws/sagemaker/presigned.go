package sagemaker

import (
	"encoding/base64"
	"fmt"
	"slices"
)

const (
	defaultURLExpiry     = 300
	defaultSessionExpiry = 43200
)

// PresignedURL is a URL CreatePresignedDomainUrl made, with what the call asked for.
type PresignedURL struct {
	Region          string
	DomainID        string
	UserProfileName string
	SpaceName       string
	LandingURI      string
	// ExpiresInSeconds is 300 and SessionExpirationDurationInSeconds 43200
	// unless the call set them.
	ExpiresInSeconds                   int
	SessionExpirationDurationInSeconds int
	URL                                string
}

type presignInput struct {
	DomainId                           *string
	ExpiresInSeconds                   *int32
	LandingUri                         *string
	SessionExpirationDurationInSeconds *int32
	SpaceName                          *string
	UserProfileName                    *string
}

type presignOutput struct {
	AuthorizedUrl string
}

func (s *Server) createPresignedDomainURL(c *call, in *presignInput) (any, *apiError) {
	var v violations
	checkProfile(&v, &profileInput{in.DomainId, in.UserProfileName})
	v.between(in.ExpiresInSeconds, "expiresInSeconds", 5, defaultURLExpiry)
	v.between(in.SessionExpirationDurationInSeconds, "sessionExpirationDurationInSeconds", 1800, defaultSessionExpiry)
	v.str(in.SpaceName, "spaceName", nameFormat, false)
	v.str(in.LandingUri, "landingUri", landingURIFormat, false)
	if err := v.err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rs := s.lookupRegion(c.region)
	d, err := s.domainOf(rs, c.region, *in.DomainId)
	if err != nil {
		return nil, err
	}
	if d.AuthMode != "IAM" {
		return nil, validationError("CreatePresignedDomainUrl can only be called for a domain whose authentication mode is IAM.")
	}
	key := profileKey(d.DomainID, *in.UserProfileName)
	if _, ok := rs.profiles[key]; !ok {
		return nil, notFound("User profile %s does not exist.", s.arn(c.region, "user-profile/"+key))
	}
	if in.SpaceName != nil {
		if _, ok := rs.spaces[profileKey(d.DomainID, *in.SpaceName)]; !ok {
			return nil, notFound("Space %s does not exist.", s.arn(c.region, "space/"+profileKey(d.DomainID, *in.SpaceName)))
		}
	}
	token := base64.RawURLEncoding.EncodeToString(fmt.Appendf(nil, "%s/%s/%d", d.DomainID, *in.UserProfileName, s.next()))
	u := PresignedURL{
		Region: c.region, DomainID: d.DomainID, UserProfileName: *in.UserProfileName, SpaceName: deref(in.SpaceName),
		LandingURI: deref(in.LandingUri), ExpiresInSeconds: defaultURLExpiry, SessionExpirationDurationInSeconds: defaultSessionExpiry,
		URL: d.URL + "/auth?token=" + token,
	}
	if in.ExpiresInSeconds != nil {
		u.ExpiresInSeconds = int(*in.ExpiresInSeconds)
	}
	if in.SessionExpirationDurationInSeconds != nil {
		u.SessionExpirationDurationInSeconds = int(*in.SessionExpirationDurationInSeconds)
	}
	s.presigned = append(s.presigned, u)
	return presignOutput{AuthorizedUrl: u.URL}, nil
}

// PresignedURLs returns every URL CreatePresignedDomainUrl made, in order.
func (s *Server) PresignedURLs() []PresignedURL {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.presigned)
}
