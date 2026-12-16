# Schedule GitHub Actions from OpenDuty

OpenDuty core dispatches the workflow and watches its heartbeats. GitHub queues the job and supplies the runner. Remove any GitHub cron trigger for the same workload before enabling the OpenDuty schedule.

## Configure the operator

1. Apply migration 0093 and upgrade the API and timer processes. Install a GitHub App on the selected repositories with **Actions: Read and write**. The dispatch token is restricted to one repository. Existing evidence collection requests its own read-only token and also needs Checks read access.
2. On timer workers set `OPENDUTY_GITHUB_APP_ID` and `OPENDUTY_GITHUB_APP_KEY_FILE`. Mount the App private key read-only. This integration uses [GitHub's workflow dispatch API](https://docs.github.com/en/rest/actions/workflows#create-a-workflow-dispatch-event) version 2026-03-10, which returns a run ID.
3. Set the same `OPENDUTY_GITHUB_WORKFLOWS` JSON array on every API and timer replica. Each entry authorizes managers of one organization to dispatch one workflow at one ref. Find the organization ID in `GET /api/v1/me`. Use the installation ID from the GitHub App installation, distinct from the App ID.

```json
[
  {
    "org_id": "00000000-0000-0000-0000-000000000001",
    "installation_id": 123456,
    "repository": "acme/infrastructure",
    "workflow": "backup.yml",
    "ref": "main"
  }
]
```

Only approve trusted refs. Treat workflow inputs as untrusted data and validate them in the job. Keep credentials in GitHub secrets. OpenDuty persists inputs as plain JSON. A GitHub webhook route alone grants no permission to dispatch.

For cancellations that stop a runner before its final heartbeat, subscribe the App to workflow run events, point it at `/webhooks/github` and configure `OPENDUTY_GITHUB_WEBHOOK_SECRET` on the API. Signed failure and cancellation events can then close out the matching run. Without this fallback, a missing heartbeat still triggers a start or runtime alert.

## Set up the workflow

Put the workflow on the repository's default branch. In **Heartbeats → Schedule workflow**, select a service and approved target. For a daily backup enter `0 2 * * *`, `Europe/Rome` and `{"environment":"production"}`. Preview the next execution and create the paused schedule.

Save the one-time URL as the repository secret `OPENDUTY_PING_URL`. Each schedule needs its own secret. Append the GitHub run ID as shown on **both** steps. The existing [heartbeat action](https://github.com/openduty/heartbeat-action/tree/v1.0.0) appends the status suffix. OpenDuty accepts only run IDs returned by GitHub for this schedule. Use one start and one final heartbeat per workflow run.

```yaml
name: Daily backup
on:
  workflow_dispatch:
    inputs:
      environment:
        type: choice
        options: [production, staging]
        required: true
permissions:
  contents: read
jobs:
  backup:
    runs-on: ubuntu-latest
    steps:
      - uses: openduty/heartbeat-action@v1.0.0
        continue-on-error: true
        with:
          ping-url: ${{ secrets.OPENDUTY_PING_URL }}_${{ github.run_id }}
          status: start
      - uses: actions/checkout@v4
      - run: ./backup.sh
        env:
          BACKUP_ENVIRONMENT: ${{ inputs.environment }}
      - uses: openduty/heartbeat-action@v1.0.0
        if: always()
        with:
          ping-url: ${{ secrets.OPENDUTY_PING_URL }}_${{ github.run_id }}
          status: ${{ job.status }}
```

Choose **Resume** after the secret and workflow are ready. **Run now** dispatches a real job without changing the next cron time. Pause stops future dispatches. Running jobs remain monitored. A GitHub rerun reuses its run ID, so use Run now for a fresh monitored execution.

## Timing and recovery

- Five cron fields use the selected IANA timezone. A skipped local hour has no occurrence. A repeated hour can run twice. Use UTC for uniform intervals.
- PostgreSQL stores the next due time and every execution. A late slot beyond the start grace opens a missed-run incident. After extended downtime the scheduler reports the missed slot once and advances to the next future occurrence.
- By default a failed token request, connection failure before sending, HTTP 429 or HTTP 503 gets up to three retries after 5, 10 and 20 seconds. An ambiguous dispatch, including a lost response after sending or a reclaimed dispatch lease, opens a dispatch-uncertain incident. Check GitHub before running again. Make the workload idempotent.
- Start grace defaults to 300 seconds from acceptance. Runtime defaults to 1800 seconds from the first start heartbeat. Failures, cancellations, missed starts, overruns and exhausted dispatch attempts open an incident on the selected service. A successful heartbeat resolves it under the service's normal incident rules. Late results cannot reverse a newer completed run.
- History shows the latest 25 runs per schedule. Each accepted run links to GitHub. Schedules may overlap if the workload outlasts the interval. Use GitHub concurrency controls if this is unsafe.
