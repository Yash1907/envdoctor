# Security policy

Envdoctor scans files read-only and never executes project code. It never prints dotenv values in findings, annotations, or diagnostics, and never persists raw values. The scanner processes file contents in memory. Drift checks compare fingerprints of supported defaults using a fresh random key for each scan. Findings contain only variable names, source locations, and a description of the difference.

The opt-in `--sync-example` command appends empty declarations to the root `.env.example`. It preserves existing values and never copies values into new declarations.

## Reporting a vulnerability

Use **Report a vulnerability** under the repository’s **Security** tab if private reporting is enabled. Otherwise, contact a maintainer privately. Share the affected version, expected behavior, and a minimal example with dummy values. Keep real credentials and confidential files out of reports.
