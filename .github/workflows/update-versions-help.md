## Troubleshooting

The `/test` comment step uses the workflow's built-in `github.token` (GitHub Actions app token).

If the step fails with an authentication or permissions error:

1. Verify the reusable workflow grants `pull-requests: write` to `github.token`
2. Verify the calling workflow does not restrict those permissions
