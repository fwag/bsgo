package cli

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/openSUSE/bsgo/pkg/signd"
	"github.com/openSUSE/bsgo/pkg/signer"
	"github.com/openSUSE/bsgo/pkg/storage"
	"github.com/spf13/cobra"
)

// SSLCertSource provides the X.509 certificate of a project signing key;
// *signer.Signer satisfies it.
type SSLCertSource interface {
	SSLCert(ctx context.Context, project, flavor string) (certPEM []byte, fingerprint string, err error)
}

// SignerOpener connects to the signing daemon.
type SignerOpener func(ctx context.Context, store storage.Store) (SSLCertSource, error)

// openSignerFromEnv connects to bsgo-signd as bsgo-server does: SIGND_ADDR
// (default 127.0.0.1:5167) and, for mTLS, SIGND_TLS_CERT, SIGND_TLS_KEY and
// SIGND_SERVER_CA. It never creates keys: inspecting a project must not
// change what signs it.
func openSignerFromEnv(_ context.Context, store storage.Store) (SSLCertSource, error) {
	addr := envOr("SIGND_ADDR", "127.0.0.1:5167")
	client := signd.NewClient(addr)
	if cert := os.Getenv("SIGND_TLS_CERT"); cert != "" {
		tlsCfg, err := signd.LoadClientTLSConfig(cert, os.Getenv("SIGND_TLS_KEY"), os.Getenv("SIGND_SERVER_CA"))
		if err != nil {
			return nil, fmt.Errorf("loading signd client TLS config: %w", err)
		}
		client = signd.NewTLSClient(addr, tlsCfg)
	}
	return signer.New(client, store, signer.Config{NoAutoCreate: true}), nil
}

func newProjectSignkeyCmd(store storage.Store, opts *OutputOptions, open SignerOpener) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "signkey",
		Short: "Inspect the signing key of a project",
		Long: `Inspect the signing key of a project. Keys are created and extended by bsgo-server
on first use; these commands only read them.`,
	}
	cmd.AddCommand(newProjectSSLCertCmd(store, opts, open))
	return cmd
}

func newProjectSSLCertCmd(store storage.Store, opts *OutputOptions, open SignerOpener) *cobra.Command {
	var flavor string
	cmd := &cobra.Command{
		Use:   "sslcert <project>",
		Short: "Print the project certificate (_projectcert.crt) derived from the signing key",
		Long: `Print the PEM X.509 certificate of the key that signs <project>: the certificate that
builds of recipes with "# needssslcertforbuild" (kernels, kernel modules, bootloaders)
receive as _projectcert.crt and that the kernel and the boot loader trust. It is
derived deterministically from the OpenPGP key like 'sign -C' of OBS, with key
inheritance along the project namespace (SUSE:SLFO:1.2 falls back to SUSE:SLFO and
SUSE). A project without a key is an error; keys are created by the server.

The certificate comes from bsgo-signd (SIGND_ADDR, default 127.0.0.1:5167; for mTLS
SIGND_TLS_CERT, SIGND_TLS_KEY and SIGND_SERVER_CA, as for bsgo-server).

Output: the fingerprint of the signing key and the PEM certificate. With --json a
single object {"project", "flavor", "fingerprint", "certificate"} is written to
stdout and nothing else; with --quiet only the PEM. Errors go to stderr.

Examples:
  # Show the certificate of a project:
  bsgo project signkey sslcert SUSE:SLFO:1.2

  # Machine-readable, then inspect with openssl:
  bsgo project signkey sslcert SUSE:SLFO:1.2 --json | jq -r .certificate | openssl x509 -noout -text`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			if ctx == nil {
				ctx = context.Background()
			}
			certs, err := open(ctx, store)
			if err != nil {
				return fmt.Errorf("connecting to bsgo-signd: %w", err)
			}
			pem, fingerprint, err := certs.SSLCert(ctx, args[0], flavor)
			if err != nil {
				return fmt.Errorf("certificate of %s: %w", args[0], err)
			}
			result := map[string]string{
				"project": args[0], "flavor": flavor, "fingerprint": fingerprint, "certificate": string(pem),
			}
			human := fmt.Sprintf("Project:     %s\nFingerprint: %s\n\n%s", args[0], fingerprint, strings.TrimRight(string(pem), "\n"))
			return Render(cmd.OutOrStdout(), human, result, strings.TrimRight(string(pem), "\n"), *opts)
		},
	}
	cmd.Flags().StringVar(&flavor, "flavor", signer.DefaultFlavor, "Signing key flavor")
	return cmd
}
