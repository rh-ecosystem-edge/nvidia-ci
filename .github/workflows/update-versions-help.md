## Troubleshooting

The `/test` comment step uses the workflow's built-in `github.token` (GitHub Actions app token).

If the step fails with an authentication or permissions error:

1. Verify the workflow has `pull-requests: write` permission (set in the workflow YAML)
2. Check that `github.token` is not restricted by repository or organization settings
   - Go to **Repository Settings > Actions > General > Workflow permissions**
   - Ensure "Read and write permissions" is selected
