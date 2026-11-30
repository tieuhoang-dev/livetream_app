package app

import (
	"fmt"
	"net"
	"strings"

	"github.com/gin-gonic/gin"
)

// configureTrustedProxies trusts only explicitly configured proxy IPs or CIDRs.
// The edge proxy must sanitize X-Forwarded-For before forwarding traffic.
func configureTrustedProxies(router *gin.Engine, raw string) error {
	var proxies []string
	if strings.TrimSpace(raw) != "" {
		for _, entry := range strings.Split(raw, ",") {
			entry = strings.TrimSpace(entry)
			if net.ParseIP(entry) == nil {
				_, network, err := net.ParseCIDR(entry)
				if err != nil {
					return fmt.Errorf("TRUSTED_PROXIES: invalid IP or CIDR %q", entry)
				}
				ones, _ := network.Mask.Size()
				if ones == 0 {
					return fmt.Errorf("TRUSTED_PROXIES: refusing trust-all CIDR %q", entry)
				}
			}
			proxies = append(proxies, entry)
		}
	}
	// Do not enable alternate headers that bypass the trusted peer check.
	router.TrustedPlatform = ""
	router.RemoteIPHeaders = []string{"X-Forwarded-For"}
	if err := router.SetTrustedProxies(proxies); err != nil {
		return fmt.Errorf("TRUSTED_PROXIES: %w", err)
	}
	return nil
}
