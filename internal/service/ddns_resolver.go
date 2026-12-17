package service

import (
	"context"
	"log/slog"
	"net"
	"net/netip"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/akatsukisky/sub-manager-go/internal/domain"
)

const ddnsResolveInterval = 5 * time.Minute

// DDNSResolver periodically resolves DNS A/AAAA records for all enabled DDNS
// known_source entries so dynamic home IPs stay tagged automatically.
type DDNSResolver struct {
	repo   *domain.AuditRepo
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

func NewDDNSResolver(repo *domain.AuditRepo) *DDNSResolver {
	return &DDNSResolver{repo: repo}
}

func (r *DDNSResolver) Start(parent context.Context) {
	ctx, cancel := context.WithCancel(parent)
	r.cancel = cancel
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		// Initial resolve shortly after startup.
		r.ResolveAll(ctx)
		ticker := time.NewTicker(ddnsResolveInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				r.ResolveAll(ctx)
			}
		}
	}()
}

func (r *DDNSResolver) Stop() {
	if r.cancel != nil {
		r.cancel()
	}
	r.wg.Wait()
}

func (r *DDNSResolver) ResolveAll(ctx context.Context) {
	sources, err := r.repo.FindAllKnownSources()
	if err != nil {
		slog.Warn("ddns resolver: failed to load known sources", "err", err)
		return
	}
	for _, s := range sources {
		if !s.Enabled || s.MatchType != domain.KnownSourceDDNS {
			continue
		}
		if ctx.Err() != nil {
			return
		}
		_, _ = r.ResolveOne(ctx, s.ID)
	}
}

// ResolveOne resolves a single DDNS known_source by ID and persists the result.
func (r *DDNSResolver) ResolveOne(ctx context.Context, id int64) ([]string, error) {
	src, err := r.repo.FindKnownSourceByID(id)
	if err != nil || src == nil || src.MatchType != domain.KnownSourceDDNS {
		return nil, err
	}
	host := strings.TrimSpace(src.MatchValue)
	if host == "" {
		return nil, nil
	}

	lookupCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	addrs, err := net.DefaultResolver.LookupIPAddr(lookupCtx, host)
	if err != nil {
		slog.Warn("ddns lookup failed", "id", id, "host", host, "err", err)
		return nil, err
	}

	seen := make(map[string]bool)
	var ips []string
	for _, a := range addrs {
		if parsed, ok := netip.AddrFromSlice(a.IP); ok {
			s := parsed.Unmap().String()
			if !seen[s] {
				seen[s] = true
				ips = append(ips, s)
			}
		}
	}
	sort.Strings(ips)

	if err := r.repo.UpdateKnownSourceResolved(id, strings.Join(ips, ","), time.Now().UTC()); err != nil {
		slog.Warn("ddns persist failed", "id", id, "err", err)
		return ips, err
	}
	slog.Info("ddns resolved", "id", id, "name", src.Name, "host", host, "ips", ips)
	return ips, nil
}
