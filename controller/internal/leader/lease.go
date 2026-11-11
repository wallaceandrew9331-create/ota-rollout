package leader

import (
	"context"
	"log/slog"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/leaderelection"
	"k8s.io/client-go/tools/leaderelection/resourcelock"
)

// Lease elects a leader with a coordination.k8s.io Lease object.
type Lease struct {
	Name, Namespace, Identity string
	LeaseDuration             time.Duration
	RenewDeadline             time.Duration
	RetryPeriod               time.Duration
	Log                       *slog.Logger
}

// Run implements Elector. It needs in-cluster credentials and RBAC to get,
// create and update leases in its namespace.
func (l *Lease) Run(ctx context.Context, lead func(context.Context)) {
	cfg, err := rest.InClusterConfig()
	if err != nil {
		l.Log.Error("leader: not running in a cluster", "err", err)
		return
	}
	client := kubernetes.NewForConfigOrDie(cfg)
	lock := &resourcelock.LeaseLock{
		LeaseMeta:  metav1.ObjectMeta{Name: l.Name, Namespace: l.Namespace},
		Client:     client.CoordinationV1(),
		LockConfig: resourcelock.ResourceLockConfig{Identity: l.Identity},
	}
	for ctx.Err() == nil {
		leaderelection.RunOrDie(ctx, leaderelection.LeaderElectionConfig{
			Lock:            lock,
			LeaseDuration:   l.LeaseDuration,
			RenewDeadline:   l.RenewDeadline,
			RetryPeriod:     l.RetryPeriod,
			ReleaseOnCancel: true, // hand over immediately on graceful shutdown
			Name:            l.Name,
			Callbacks: leaderelection.LeaderCallbacks{
				OnStartedLeading: lead,
				OnStoppedLeading: func() { l.Log.Info("leader: lease lost or released", "identity", l.Identity) },
				OnNewLeader: func(id string) {
					if id != l.Identity {
						l.Log.Info("leader: following", "leader", id)
					}
				},
			},
		})
	}
}
