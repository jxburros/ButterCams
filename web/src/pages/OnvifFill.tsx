// The ONVIF box of the camera form: asks the camera for its make, model and
// stream addresses (spec 11.4) and fills in the connection fields.

import { useState } from 'react';
import { api } from '../api/client';
import type { OnvifInfo, OnvifProfile } from '../api/types';
import { Alert } from '../components/Alert';
import { TextField } from '../components/Fields';
import { formatCodec, formatFps, formatResolution } from '../lib/format';
import { serverErrors } from '../lib/forms';
import { checkPort } from '../lib/validate';

export interface OnvifStart {
  /** Device service address found by a search. */
  serviceUrl: string;
  /** The host it was found on; the address is used only while the Host field still says this. */
  host: string;
  port: number;
}

interface OnvifFillProps {
  /** Current values of the form's connection fields. */
  host: string;
  username: string;
  password: string;
  /** The saved camera whose password is used when none is typed. */
  cameraId: string | null;
  start: OnvifStart | null;
  disabled: boolean;
  /** Fills in the form. `sub` is null when the live grid stream should be left as it is. */
  onApply: (main: OnvifProfile, sub: OnvifProfile | null, info: OnvifInfo) => void;
  onBusy: (busy: boolean) => void;
}

/** Whether a sub stream can go in the sub stream path field: it must be on the main stream's host and port. */
export function fitsSubStream(main: OnvifProfile, sub: OnvifProfile): boolean {
  return sub.host === main.host && sub.port === main.port && sub.path !== main.path && sub.path !== '';
}

function deviceTitle(info: OnvifInfo): string {
  const name = [info.manufacturer, info.model].filter((part) => part !== '').join(' ');
  return name === '' ? 'The camera' : name;
}

export function OnvifFill({ host, username, password, cameraId, start, disabled, onApply, onBusy }: OnvifFillProps) {
  const [port, setPort] = useState(String(start?.port ?? 80));
  const [onvifUser, setOnvifUser] = useState('');
  const [onvifPassword, setOnvifPassword] = useState('');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [portError, setPortError] = useState<string | undefined>(undefined);
  const [info, setInfo] = useState<OnvifInfo | null>(null);
  const [mainToken, setMainToken] = useState('');
  const [subToken, setSubToken] = useState('');

  const useFound = start !== null && start.host === host.trim() && port.trim() === String(start.port);

  async function query() {
    setError(null);
    setInfo(null);
    const pe = useFound ? null : checkPort(port);
    setPortError(pe ?? undefined);
    if (pe) return;
    if (!useFound && host.trim() === '') {
      setError('Enter the camera’s host above first.');
      return;
    }
    const user = onvifUser.trim() !== '' ? onvifUser.trim() : username.trim();
    const pass = onvifUser.trim() !== '' ? onvifPassword : password;
    setBusy(true);
    onBusy(true);
    try {
      const result = await api.onvifQuery({
        id: cameraId ?? undefined,
        serviceUrl: useFound ? start.serviceUrl : undefined,
        host: host.trim(),
        port: Number(port.trim()),
        username: user,
        password: pass,
      });
      setInfo(result);
      if (result.ok) {
        const main = result.profiles.find((p) => p.token === result.mainProfile);
        const sub = result.profiles.find((p) => p.token === result.subProfile) ?? null;
        setMainToken(main?.token ?? '');
        setSubToken(sub?.token ?? '');
        if (main) onApply(main, sub, result);
      }
    } catch (err) {
      const failure = serverErrors(err, ['host', 'onvifPort', 'serviceUrl', 'password'] as const);
      setError(
        failure.fields.host ??
          failure.fields.onvifPort ??
          failure.fields.serviceUrl ??
          failure.fields.password ??
          failure.message,
      );
    } finally {
      setBusy(false);
      onBusy(false);
    }
  }

  function pickMain(profile: OnvifProfile) {
    if (info === null) return;
    setMainToken(profile.token);
    const sub = info.profiles.find((p) => p.token === subToken) ?? null;
    const keep = sub !== null && fitsSubStream(profile, sub) ? sub : null;
    if (keep === null) setSubToken('');
    onApply(profile, keep, info);
  }

  function pickSub(profile: OnvifProfile) {
    if (info === null) return;
    const main = info.profiles.find((p) => p.token === mainToken);
    if (!main) return;
    setSubToken(profile.token);
    onApply(main, profile, info);
  }

  const main = info?.profiles.find((p) => p.token === mainToken);

  return (
    <fieldset>
      <legend>ONVIF (optional)</legend>
      <p className="field-hint">
        Most cameras can tell ButterCams their stream addresses over ONVIF, so the path and sub stream path need not be
        looked up. ONVIF must be switched on in the camera. The host, user name and password above are used unless an
        ONVIF user is entered here.
      </p>
      {useFound ? (
        <p className="field-hint">
          Found on the network at <span className="mono wrap-anywhere">{start.serviceUrl}</span>.
        </p>
      ) : null}
      <div className="form-grid form-grid-3">
        <TextField
          label="ONVIF port"
          value={port}
          onChange={setPort}
          error={portError}
          inputMode="numeric"
          maxLength={5}
          hint="Usually 80, the camera’s web port; some cameras use 8000, 8080 or 8899."
        />
        <TextField
          label="ONVIF user name"
          value={onvifUser}
          onChange={setOnvifUser}
          spellCheck={false}
          autoCapitalize="none"
          autoComplete="off"
          hint="Only if it differs from the camera’s."
        />
        <TextField
          label="ONVIF password"
          type="password"
          value={onvifPassword}
          onChange={setOnvifPassword}
          autoComplete="new-password"
          disabled={onvifUser.trim() === ''}
        />
      </div>
      <div className="button-row">
        <button type="button" className="button" disabled={disabled || busy} onClick={() => void query()}>
          {busy ? 'Asking the camera…' : 'Get streams from the camera'}
        </button>
      </div>
      {error ? <Alert kind="error">{error}</Alert> : null}
      {info && !info.ok ? <Alert kind="error">ONVIF did not work: {info.error || 'the camera did not answer.'}</Alert> : null}
      {info && info.ok ? (
        <div role="status">
          <Alert kind="success">
            {deviceTitle(info)}
            {info.firmware ? `, firmware ${info.firmware}` : ''} answered.{' '}
            {main
              ? 'Host, port and path were filled in from the stream marked “Recorded”' +
                (subToken !== '' ? ', the sub stream path from the one marked “Live grid”.' : '.') +
                ' Use Test connection to check them, then save.'
              : 'Choose the stream to record below.'}
          </Alert>
          <div className="table-wrap">
            <table>
              <thead>
                <tr>
                  <th scope="col">Stream</th>
                  <th scope="col">Codec</th>
                  <th scope="col">Resolution</th>
                  <th scope="col">Frame rate</th>
                  <th scope="col">Address</th>
                  <th scope="col">Use</th>
                </tr>
              </thead>
              <tbody>
                {info.profiles.map((profile) => {
                  const recordable =
                    profile.rtspUrl !== '' && (profile.videoCodec === 'h264' || profile.videoCodec === 'h265');
                  const subOk =
                    main !== undefined &&
                    profile.token !== main.token &&
                    profile.videoCodec === 'h264' &&
                    fitsSubStream(main, profile);
                  return (
                    <tr key={profile.token}>
                      <th scope="row">{profile.name || profile.token}</th>
                      <td>{formatCodec(profile.videoCodec)}</td>
                      <td>{formatResolution(profile.width, profile.height)}</td>
                      <td>{profile.fps > 0 ? formatFps(profile.fps) : '—'}</td>
                      <td className="mono wrap-anywhere cell-path">{profile.rtspUrl || profile.error || '—'}</td>
                      <td>
                        <div className="button-row">
                          {profile.token === mainToken ? (
                            <strong>Recorded</strong>
                          ) : (
                            <button
                              type="button"
                              className="button button-small"
                              disabled={!recordable || disabled}
                              onClick={() => pickMain(profile)}
                              aria-label={`Record ${profile.name || profile.token}`}
                            >
                              Record
                            </button>
                          )}
                          {profile.token === subToken ? (
                            <strong>Live grid</strong>
                          ) : subOk ? (
                            <button
                              type="button"
                              className="button button-small"
                              disabled={disabled}
                              onClick={() => pickSub(profile)}
                              aria-label={`Use ${profile.name || profile.token} for the live grid`}
                            >
                              Live grid
                            </button>
                          ) : null}
                        </div>
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        </div>
      ) : null}
      {info && info.warnings.length > 0 ? (
        <Alert kind="warning">
          <ul className="plain-list">
            {info.warnings.map((warning) => (
              <li key={warning}>{warning}</li>
            ))}
          </ul>
        </Alert>
      ) : null}
    </fieldset>
  );
}
