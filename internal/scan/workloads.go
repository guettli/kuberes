package scan

import (
	"context"
	"fmt"
	"regexp"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

const (
	kindDeployment  = "Deployment"
	kindStatefulSet = "StatefulSet"
	kindDaemonSet   = "DaemonSet"
	kindReplicaSet  = "ReplicaSet"
	kindCronJob     = "CronJob"
	kindJob         = "Job"
	kindPod         = "Pod"
	kindNode        = "Node"
)

// key identifies a workload.
type key struct {
	namespace, kind, name string
}

// inventory is the workloads of the cluster and the workload of each pod.
type inventory struct {
	workloads map[key]*Workload
	// podOwner maps namespace/pod of a running pod to its workload.
	podOwner map[string]key
}

func podID(namespace, pod string) string {
	return namespace + "/" + pod
}

// listWorkloads lists the workloads of the namespaces (all if empty) and
// assigns the running pods to them.
func listWorkloads(ctx context.Context, kube kubernetes.Interface, namespaces []string) (*inventory, error) {
	inv := &inventory{workloads: map[key]*Workload{}, podOwner: map[string]key{}}

	if len(namespaces) == 0 {
		namespaces = []string{metav1.NamespaceAll}
	}

	for _, ns := range namespaces {
		err := inv.addNamespace(ctx, kube, ns)
		if err != nil {
			return nil, err
		}
	}

	return inv, nil
}

func (inv *inventory) add(namespace, kind, name string, spec *corev1.PodSpec) {
	inv.workloads[key{namespace, kind, name}] = &Workload{
		Namespace:  namespace,
		Kind:       kind,
		Name:       name,
		Pods:       []string{},
		Containers: containersOf(spec),
	}
}

//nolint:gocognit,cyclop // one list call per kind, nothing to split.
func (inv *inventory) addNamespace(ctx context.Context, kube kubernetes.Interface, ns string) error {
	opts := metav1.ListOptions{}
	apps := kube.AppsV1()
	batch := kube.BatchV1()

	deployments, err := apps.Deployments(ns).List(ctx, opts)
	if err != nil {
		return fmt.Errorf("listing deployments: %w", err)
	}

	for i := range deployments.Items {
		d := &deployments.Items[i]
		inv.add(d.Namespace, kindDeployment, d.Name, &d.Spec.Template.Spec)
	}

	statefulSets, err := apps.StatefulSets(ns).List(ctx, opts)
	if err != nil {
		return fmt.Errorf("listing statefulsets: %w", err)
	}

	for i := range statefulSets.Items {
		s := &statefulSets.Items[i]
		inv.add(s.Namespace, kindStatefulSet, s.Name, &s.Spec.Template.Spec)
	}

	daemonSets, err := apps.DaemonSets(ns).List(ctx, opts)
	if err != nil {
		return fmt.Errorf("listing daemonsets: %w", err)
	}

	for i := range daemonSets.Items {
		d := &daemonSets.Items[i]
		inv.add(d.Namespace, kindDaemonSet, d.Name, &d.Spec.Template.Spec)
	}

	cronJobs, err := batch.CronJobs(ns).List(ctx, opts)
	if err != nil {
		return fmt.Errorf("listing cronjobs: %w", err)
	}

	for i := range cronJobs.Items {
		c := &cronJobs.Items[i]
		inv.add(c.Namespace, kindCronJob, c.Name, &c.Spec.JobTemplate.Spec.Template.Spec)
	}

	// A ReplicaSet or a Job with a controller is no workload of its own: its
	// pods belong to the controller, for example a Deployment, a CronJob or
	// an Argo Rollout.
	parent := map[key]key{}

	replicaSets, err := apps.ReplicaSets(ns).List(ctx, opts)
	if err != nil {
		return fmt.Errorf("listing replicasets: %w", err)
	}

	for i := range replicaSets.Items {
		r := &replicaSets.Items[i]

		k := key{r.Namespace, kindReplicaSet, r.Name}
		if owner := metav1.GetControllerOf(r); owner != nil {
			parent[k] = key{r.Namespace, owner.Kind, owner.Name}
			continue
		}

		inv.add(r.Namespace, kindReplicaSet, r.Name, &r.Spec.Template.Spec)
	}

	jobs, err := batch.Jobs(ns).List(ctx, opts)
	if err != nil {
		return fmt.Errorf("listing jobs: %w", err)
	}

	for i := range jobs.Items {
		j := &jobs.Items[i]

		k := key{j.Namespace, kindJob, j.Name}
		if owner := metav1.GetControllerOf(j); owner != nil {
			parent[k] = key{j.Namespace, owner.Kind, owner.Name}
			continue
		}

		inv.add(j.Namespace, kindJob, j.Name, &j.Spec.Template.Spec)
	}

	pods, err := kube.CoreV1().Pods(ns).List(ctx, opts)
	if err != nil {
		return fmt.Errorf("listing pods: %w", err)
	}

	for i := range pods.Items {
		inv.addPod(&pods.Items[i], parent)
	}

	return nil
}

// addPod assigns a running or pending pod to its workload. A pod without a
// controller, or a static pod (controller: its Node), is a workload of its
// own. A controller of another kind (for example an Argo Rollout, also via
// its ReplicaSet) becomes a workload with the pod spec of its first pod.
func (inv *inventory) addPod(pod *corev1.Pod, parent map[key]key) {
	if pod.Status.Phase != corev1.PodRunning && pod.Status.Phase != corev1.PodPending {
		return
	}

	k := key{pod.Namespace, kindPod, pod.Name}
	if owner := metav1.GetControllerOf(pod); owner != nil && owner.Kind != kindNode {
		k = key{pod.Namespace, owner.Kind, owner.Name}
		if p, ok := parent[k]; ok {
			k = p
		}
	}

	w, ok := inv.workloads[k]
	if !ok {
		inv.add(k.namespace, k.kind, k.name, &pod.Spec)
		w = inv.workloads[k]
	}

	w.Pods = append(w.Pods, pod.Name)
	inv.podOwner[podID(pod.Namespace, pod.Name)] = k
}

// containersOf returns the containers and the native sidecars (init
// containers which keep running) of a pod spec.
func containersOf(spec *corev1.PodSpec) []Container {
	var containers []Container

	for i := range spec.InitContainers {
		c := &spec.InitContainers[i]
		if c.RestartPolicy != nil && *c.RestartPolicy == corev1.ContainerRestartPolicyAlways {
			containers = append(containers, containerOf(c))
		}
	}

	for i := range spec.Containers {
		containers = append(containers, containerOf(&spec.Containers[i]))
	}

	return containers
}

func containerOf(c *corev1.Container) Container {
	return Container{
		Name:                c.Name,
		Requests:            resourcesOf(c.Resources.Requests),
		Limits:              resourcesOf(c.Resources.Limits),
		Usage:               UnsetResources,
		RecommendedRequests: UnsetResources,
		RecommendedLimits:   UnsetResources,
	}
}

func resourcesOf(list corev1.ResourceList) Resources {
	r := UnsetResources
	if q, ok := list[corev1.ResourceCPU]; ok {
		r.CPU = q.MilliValue()
	}

	if q, ok := list[corev1.ResourceMemory]; ok {
		r.Memory = q.Value()
	}

	return r
}

// safe is the alphabet of the random suffix of a pod name and of the
// pod-template-hash (k8s.io/apimachinery/pkg/util/rand): no vowels, so
// web-migrate-x7k2p (Job web-migrate) is no pod of Deployment web.
const safe = `[bcdfghjklmnpqrstvwxz2456789]`

// suffixPattern: a name plus the random suffix of a pod.
const suffixPattern = `^%s-` + safe + `{5}$`

// hashPattern: the pod-template-hash of a ReplicaSet of a Deployment, the
// decimal digits of a uint32 mapped to the safe alphabet.
const hashPattern = `[4-9bcdf]{1,10}`

// Pod names of the controllers, for pods of the history which no longer
// run. Workloads of other kinds count only their current pods. The API
// server cuts a generated name to 63 characters: the pods of a workload
// with a name longer than about 45 characters do not match.
var podNamePatterns = map[string]string{
	kindDeployment:  `^%s-` + hashPattern + `-` + safe + `{5}$`,
	kindStatefulSet: `^%s-[0-9]+$`,
	kindDaemonSet:   suffixPattern,
	kindCronJob:     `^%s-[0-9]+-` + safe + `{5}$`,
	kindJob:         suffixPattern,
	kindReplicaSet:  suffixPattern,
}

// ownerOf returns the workload of a pod: the controller of a running pod,
// else the workload whose pod names match the name. ok is false if no
// workload matches.
func (inv *inventory) ownerOf(namespace, pod string, matchers map[key]*regexp.Regexp) (key, bool) {
	if k, ok := inv.podOwner[podID(namespace, pod)]; ok {
		return k, true
	}

	var found key

	ok := false

	for k, re := range matchers {
		if k.namespace != namespace || !re.MatchString(pod) {
			continue
		}
		// Pod web-1-abcde matches Deployment web and DaemonSet web-1: the
		// longer name is the more specific match. For the same name, take
		// the same kind on every scan.
		if !ok || len(k.name) > len(found.name) || (len(k.name) == len(found.name) && k.kind < found.kind) {
			found, ok = k, true
		}
	}

	return found, ok
}

func (inv *inventory) podNameMatchers() map[key]*regexp.Regexp {
	matchers := map[key]*regexp.Regexp{}

	for k := range inv.workloads {
		if pattern, ok := podNamePatterns[k.kind]; ok {
			matchers[k] = regexp.MustCompile(fmt.Sprintf(pattern, regexp.QuoteMeta(k.name)))
		}
	}

	return matchers
}
