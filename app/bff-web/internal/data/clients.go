package data

import (
	"github.com/media-project/media-project/app/bff-web/internal/biz"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	drmv1 "github.com/media-project/media-project/api/drm/v1"
	gslbv1 "github.com/media-project/media-project/api/gslb/v1"
	interactv1 "github.com/media-project/media-project/api/interact/v1"
	livev1 "github.com/media-project/media-project/api/live/v1"
	qoev1 "github.com/media-project/media-project/api/qoe/v1"
	vodv1 "github.com/media-project/media-project/api/vod/v1"
)

// Endpoints configures downstream gRPC addresses.
type Endpoints struct {
	QoeAddr      string
	VodAddr      string
	LiveAddr     string
	GslbAddr     string
	DrmAddr      string
	InteractAddr string
}

// NewDownstreamClients dials downstream Kratos gRPC endpoints lazily.
func NewDownstreamClients(ep Endpoints) (biz.DownstreamClients, func(), error) {
	var conns []*grpc.ClientConn
	dial := func(addr string) (*grpc.ClientConn, error) {
		c, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
		if err != nil {
			return nil, err
		}
		conns = append(conns, c)
		return c, nil
	}

	var clients biz.DownstreamClients
	if ep.VodAddr != "" {
		c, err := dial(ep.VodAddr)
		if err != nil {
			return clients, func() {}, err
		}
		clients.Vod = vodv1.NewVodServiceClient(c)
	}
	if ep.LiveAddr != "" {
		c, err := dial(ep.LiveAddr)
		if err != nil {
			return clients, func() {}, err
		}
		clients.Live = livev1.NewLiveServiceClient(c)
	}
	if ep.GslbAddr != "" {
		c, err := dial(ep.GslbAddr)
		if err != nil {
			return clients, func() {}, err
		}
		clients.Gslb = gslbv1.NewGslbServiceClient(c)
	}
	if ep.DrmAddr != "" {
		c, err := dial(ep.DrmAddr)
		if err != nil {
			return clients, func() {}, err
		}
		clients.Drm = drmv1.NewDrmServiceClient(c)
	}
	if ep.QoeAddr != "" {
		c, err := dial(ep.QoeAddr)
		if err != nil {
			return clients, func() {}, err
		}
		clients.Qoe = qoev1.NewQoeServiceClient(c)
	}
	if ep.InteractAddr != "" {
		c, err := dial(ep.InteractAddr)
		if err != nil {
			return clients, func() {}, err
		}
		clients.Interact = interactv1.NewInteractServiceClient(c)
	}

	cleanup := func() {
		for _, c := range conns {
			_ = c.Close()
		}
	}
	return clients, cleanup, nil
}
