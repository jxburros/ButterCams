import { useEffect, useRef, useState } from 'react';
import { api, errorMessage } from '../../api/client';
import type { SystemInfo, UpdateStatus } from '../../api/types';
import { Alert } from '../../components/Alert';
import { CheckboxField } from '../../components/Fields';
import { ConfirmDialog } from '../../components/ConfirmDialog';
import { formatBytes, formatDate, formatDateTime } from '../../lib/format';

interface SectionProps {
  system: SystemInfo;
  onUpdated: (system: SystemInfo) => void;
}

const POLL_MS = 1000;
const RESTART_POLL_MS = 3000;

/**
 * The update center (spec 11.5). ButterCams contacts GitHub only when
 * "Check for updates" or "Install" is pressed here.
 */
export function UpdateSection({ system, onUpdated }: SectionProps) {
  const [status, setStatus] = useState<UpdateStatus | null>(null);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [checking, setChecking] = useState(false);
  const [preview, setPreview] = useState(system.updates?.includePreview ?? false);
  const [previewError, setPreviewError] = useState<string | null>(null);
  const [confirming, setConfirming] = useState(false);
  const [installing, setInstalling] = useState(false);
  const [installError, setInstallError] = useState<string | null>(null);
  /** The version that was running when the installer was started. */
  const [restartFrom, setRestartFrom] = useState<string | null>(null);
  const [restarted, setRestarted] = useState<string | null>(null);
  const timer = useRef<number | null>(null);

  useEffect(() => {
    api
      .updateStatus()
      .then(setStatus)
      .catch((err: unknown) => setLoadError(errorMessage(err)));
    return () => {
      if (timer.current !== null) window.clearTimeout(timer.current);
    };
  }, []);

  // While an installation runs, follow it; once the installer has the
  // service, wait for the service to come back.
  const state = status?.install.state;
  useEffect(() => {
    if (state !== 'downloading' && state !== 'starting' && restartFrom === null) return;
    const delay = restartFrom === null ? POLL_MS : RESTART_POLL_MS;
    timer.current = window.setTimeout(() => {
      api
        .updateStatus()
        .then((next) => {
          if (restartFrom !== null && next.current !== restartFrom) {
            setRestartFrom(null);
            setRestarted(next.current);
          } else if (restartFrom !== null && next.install.state === 'idle' && next.last !== null) {
            // Back on the old version: the installer failed.
            setRestartFrom(null);
          }
          setStatus(next);
          if (next.install.state === 'started' && restartFrom === null) setRestartFrom(next.current);
        })
        .catch(() => {
          // Expected while the service restarts; try again.
          setStatus((current) => (current ? { ...current } : current));
        });
    }, delay);
    return () => {
      if (timer.current !== null) window.clearTimeout(timer.current);
    };
  }, [status, state, restartFrom]);

  async function check() {
    setChecking(true);
    setLoadError(null);
    try {
      setStatus(await api.checkForUpdate());
    } catch (err) {
      setLoadError(errorMessage(err));
    } finally {
      setChecking(false);
    }
  }

  async function savePreview(value: boolean) {
    setPreview(value);
    setPreviewError(null);
    try {
      onUpdated(await api.updateSystem({ updates: { includePreview: value } }));
    } catch (err) {
      setPreview(!value);
      setPreviewError(errorMessage(err));
    }
  }

  async function install(version: string) {
    setInstalling(true);
    setInstallError(null);
    try {
      const next = await api.installUpdate(version);
      setStatus(next);
      setConfirming(false);
      if (next.install.state === 'started') setRestartFrom(next.current);
    } catch (err) {
      setInstallError(errorMessage(err));
    } finally {
      setInstalling(false);
    }
  }

  const checkResult = status?.check ?? null;
  const latest = checkResult?.latest ?? null;
  const inst = status?.install ?? null;
  const busy = inst !== null && (inst.state === 'downloading' || inst.state === 'starting' || inst.state === 'started');
  const last = status?.last ?? null;

  return (
    <section className="panel" aria-labelledby="update-heading">
      <h2 id="update-heading">Updates</h2>
      <p className="muted">
        Installed version: <strong>{status?.current ?? system.version}</strong>. ButterCams asks GitHub (
        <span className="mono">{status?.repo ?? 'jxburros/ButterCams'}</span>) for new versions only when you press the
        button below; it never checks on its own.
      </p>

      {loadError ? <Alert kind="error">{loadError}</Alert> : null}
      {restarted ? <Alert kind="success">ButterCams was updated to {restarted} and is running again.</Alert> : null}
      {!restarted && last ? (
        last.installed ? (
          <Alert kind="success">
            Updated from {last.from} to {last.to}
            {last.finishedAt ? ` on ${formatDateTime(last.finishedAt)}` : ''}.
          </Alert>
        ) : (
          <Alert kind="error">
            The update from {last.from} to {last.to} was not installed
            {last.exitCode !== null ? ` (installer exit code ${last.exitCode})` : ''}; version {last.from} is still
            running. The installer's log is <span className="mono wrap-anywhere">{last.log}</span>.
          </Alert>
        )
      ) : null}

      <CheckboxField
        label="Also offer preview versions"
        checked={preview}
        onChange={(value) => void savePreview(value)}
        error={previewError ?? undefined}
        hint="Previews (like 2.3.0-beta.1) carry the newest changes before they are released as stable versions. Leave this off on servers that must not be disturbed."
      />

      <div className="button-row">
        <button type="button" className="button" disabled={checking || busy} onClick={() => void check()}>
          {checking ? 'Checking…' : 'Check for updates'}
        </button>
      </div>

      {checkResult && checkResult.error ? (
        <Alert kind="error">The check did not work: {checkResult.error}.</Alert>
      ) : null}
      {checkResult && !checkResult.error && !checkResult.updateAvailable ? (
        <Alert kind="success">
          ButterCams is up to date
          {latest ? ` (the newest ${checkResult.includePreview ? 'version' : 'stable version'} is ${latest.version})` : ''}
          . Checked {formatDateTime(checkResult.checkedAt)}.
        </Alert>
      ) : null}

      {checkResult && checkResult.updateAvailable && latest ? (
        <div className="update-release">
          <Alert kind="info">
            ButterCams {latest.version}
            {latest.prerelease ? ' (preview)' : ''} is available, released {formatDate(latest.publishedAt)}.{' '}
            <a href={latest.url} target="_blank" rel="noreferrer">
              Release page on GitHub
            </a>
          </Alert>
          {latest.notes ? (
            <details open>
              <summary>What's new</summary>
              <pre className="release-notes">{latest.notes}</pre>
            </details>
          ) : null}
          {status && !status.canInstall ? (
            <Alert kind="warning">
              This version cannot be installed from here: {status.reason}. Download{' '}
              <span className="mono">ButterCams-{latest.version}-setup.exe</span> from the release page and run it on the
              server.
            </Alert>
          ) : (
            <div className="button-row">
              <button
                type="button"
                className="button button-primary"
                disabled={busy}
                onClick={() => {
                  setInstallError(null);
                  setConfirming(true);
                }}
              >
                Install {latest.version}
              </button>
            </div>
          )}
        </div>
      ) : null}

      {inst && inst.state === 'downloading' ? (
        <p className="muted" role="status">
          Downloading {inst.version}: {formatBytes(inst.bytes)}
          {inst.total > 0 ? ` of ${formatBytes(inst.total)}` : ''}…
        </p>
      ) : null}
      {inst && inst.state === 'starting' ? (
        <p className="muted" role="status">
          Download checked. Starting the installer…
        </p>
      ) : null}
      {inst && inst.state === 'started' && !restarted ? (
        <Alert kind="info">
          The installer of {inst.version} is running. The service stops, is updated and starts again; recording resumes
          by itself. This page loses its connection for about a minute and shows the result when the service is back.
        </Alert>
      ) : null}
      {inst && inst.state === 'failed' ? (
        <Alert kind="error">Nothing was installed: {inst.error}</Alert>
      ) : null}

      {confirming && latest ? (
        <ConfirmDialog
          title={`Install ButterCams ${latest.version}?`}
          confirmLabel={`Install ${latest.version}`}
          busy={installing}
          error={installError}
          onConfirm={() => void install(latest.version)}
          onCancel={() => setConfirming(false)}
        >
          <p>
            ButterCams downloads the installer from GitHub ({formatBytes(latest.installerSize)}), checks it against the
            release's checksum file, and runs it.
          </p>
          <p>
            <strong>Recording stops for about a minute</strong> while the service is updated and restarted. Settings,
            recordings and accounts are kept. Choose a quiet moment.
          </p>
        </ConfirmDialog>
      ) : null}
    </section>
  );
}
