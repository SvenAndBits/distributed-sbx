package node_test

import "github.com/SvenAndBits/distributed-sbx/v2/protocol"

func testProject(namespace string, instance ...string) protocol.ProjectDescriptor {
	base := "https://github.com"
	if len(instance) > 0 {
		base = instance[0]
	}
	id := int64(101)
	return protocol.ProjectDescriptor{Provider: "github", Instance: base, Namespace: namespace, UpstreamID: &id}
}

func testSource(namespace string) *protocol.RepositorySource {
	return &protocol.RepositorySource{SSHCloneURL: "git@github.com:" + namespace + ".git", HTTPSCloneURL: "https://github.com/" + namespace + ".git"}
}
