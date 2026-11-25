package protocol

import "time"

type GoldenImage struct {
	Digest        string `json:"digest"`
	DeclaredImage string `json:"declaredImage"`
	ImageTag      string `json:"imageTag"`
}

// GoldenCheck carries all inputs needed after a project's last topic is deleted.
type GoldenCheck struct {
	Project          ProjectDescriptor `json:"project"`
	ProjectID        int64             `json:"projectId"`
	RepositorySource *RepositorySource `json:"repositorySource"`
	Dir              string            `json:"dir"`
	HubLayerYAML     []byte            `json:"hubLayerYAML"`
	WorkingBytes     int64             `json:"workingBytes"`
	GuestRegistries  []string          `json:"guestRegistries"`
	Image            GoldenImage       `json:"image"`
	Action           string            `json:"action"`
}

// DockerCacheReport is a whole per-project, per-node cache snapshot.
type DockerCacheReport struct {
	Project        int64      `json:"project"`
	Node           string     `json:"node"`
	GoldenID       string     `json:"goldenId"`
	Refs           []string   `json:"refs"`
	BuiltAt        *time.Time `json:"builtAt"`
	SizeBytes      int64      `json:"sizeBytes"`
	AllocatedBytes int64      `json:"allocatedBytes"`
	State          string     `json:"state"`
	Skipped        []string   `json:"skipped"`
	Failure        string     `json:"failure"`
}
