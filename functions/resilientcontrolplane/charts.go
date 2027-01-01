package main

// The Helm charts that k8gb.install installs.
const (
	k8gbChart      = "k8gb"
	k8gbRepository = "https://www.k8gb.io"
	// k8gbVersion is the default of spec.k8gb.version, so the XRD has it as well.
	k8gbVersion = "v0.15.0"

	ingressNginxChart      = "ingress-nginx"
	ingressNginxRepository = "https://kubernetes.github.io/ingress-nginx"
	ingressNginxVersion    = "4.0.15"
)
