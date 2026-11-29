// "Find cameras": searches the server's local networks for ONVIF cameras
// (spec 11.4) and offers to add the ones found.

import { useEffect, useRef, useState } from 'react';
import { api, errorMessage } from '../api/client';
import type { OnvifDevice, OnvifDiscoverResponse } from '../api/types';
import { Alert } from '../components/Alert';
import type { CameraPrefill } from './CameraForm';

interface CameraDiscoveryProps {
  onAdd: (prefill: CameraPrefill) => void;
  onClose: () => void;
}

function prefillFor(device: OnvifDevice): CameraPrefill {
  return {
    name: device.name || device.hardware || device.host,
    host: device.host,
    onvif: { serviceUrl: device.serviceUrl, host: device.host, port: device.port },
  };
}

export function CameraDiscovery({ onAdd, onClose }: CameraDiscoveryProps) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [result, setResult] = useState<OnvifDiscoverResponse | null>(null);
  const started = useRef(false);

  async function search() {
    setBusy(true);
    setError(null);
    try {
      setResult(await api.onvifDiscover());
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy(false);
    }
  }

  useEffect(() => {
    if (started.current) return;
    started.current = true;
    void search();
  }, []);

  const devices = result?.devices ?? [];

  return (
    <section className="panel form">
      <h2>Find cameras on the network</h2>
      <p className="field-hint">
        ButterCams asks the networks this server is on for ONVIF cameras. Only cameras on the same subnet answer, and only
        when ONVIF (sometimes called “discovery”) is switched on in them. Cameras on another subnet or VLAN can still be
        added by their address with Add camera.
      </p>
      {error ? <Alert kind="error">The search could not be run: {error}</Alert> : null}
      {busy ? (
        <p className="muted" role="status">
          Searching. This takes about 3 seconds.
        </p>
      ) : null}
      {result && !busy ? (
        devices.length === 0 ? (
          <Alert kind="info">
            No camera answered
            {result.interfaces.length > 0 ? ` on ${result.interfaces.join(', ')}` : ''}. Check that ONVIF is on in the
            cameras and that they are on the same subnet as this server.
          </Alert>
        ) : (
          <div className="table-wrap">
            <table>
              <thead>
                <tr>
                  <th scope="col">Name</th>
                  <th scope="col">Model</th>
                  <th scope="col">Address</th>
                  <th scope="col">Cameras at this address</th>
                  <th scope="col">Actions</th>
                </tr>
              </thead>
              <tbody>
                {devices.map((device) => (
                  <tr key={device.address || device.serviceUrl}>
                    <th scope="row">{device.name || '—'}</th>
                    <td>{device.hardware || '—'}</td>
                    <td className="mono wrap-anywhere">{device.host}</td>
                    <td>{device.cameras.length > 0 ? device.cameras.join(', ') : 'None yet'}</td>
                    <td>
                      <button
                        type="button"
                        className="button button-small"
                        onClick={() => onAdd(prefillFor(device))}
                        aria-label={`Add ${device.name || device.host}`}
                      >
                        Add
                      </button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )
      ) : null}
      {result && result.warnings.length > 0 ? (
        <Alert kind="warning">
          <ul className="plain-list">
            {result.warnings.map((warning) => (
              <li key={warning}>{warning}</li>
            ))}
          </ul>
        </Alert>
      ) : null}
      <div className="button-row">
        <button type="button" className="button" disabled={busy} onClick={() => void search()}>
          Search again
        </button>
        <button type="button" className="button" onClick={onClose}>
          Close
        </button>
      </div>
    </section>
  );
}
