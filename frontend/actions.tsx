import { useState, useRef, useEffect } from 'react'
import * as Dialog from '@radix-ui/react-dialog'
import { Button, DialogContent, FolderPicker, Notice, bytes } from '@panasms/ui'
import { useQueryClient } from '@tanstack/react-query'
import {
  api,
  date,
  panelKey,
  problem,
  t,
  toast,
  uncertain,
  type Action,
  type Panel,
  type Settings,
} from './model'

function Target({ action: a }: { action: Action }) {
  if (a.kind === 'revoke')
    return (
      <p>
        <strong>{a.device.name}</strong> · {a.device.folder} · {date(a.device.created)} ·{' '}
        {a.device.id.slice(0, 8)}
      </p>
    )
  if (a.kind === 'removeFolder')
    return (
      <p>
        <strong>{a.folder.path}</strong>
      </p>
    )
  if (a.kind === 'restore')
    return (
      <p>
        <strong>
          {a.folder.path}/{a.version.path}
        </strong>
        <br />
        {date(a.version.saved / 1e9)} · {bytes(a.version.size)}
      </p>
    )
  return null
}

function Token({ value }: { value: string }) {
  const field = useRef<HTMLInputElement>(null)
  const [manual, setManual] = useState(false)
  useEffect(() => field.current?.focus(), [])
  async function copy() {
    try {
      await navigator.clipboard.writeText(value)
      toast('copied')
    } catch {
      field.current?.select()
      setManual(true)
    }
  }
  return (
    <div className="drive-fields">
      <label className="field">
        {t('endpoint')}
        <input readOnly value={location.origin + '/api/v1/drive/sync'} onFocus={(e) => e.target.select()} />
      </label>
      <label className="field">
        {t('token')}
        <input
          ref={field}
          readOnly
          autoComplete="off"
          spellCheck={false}
          value={value}
          onFocus={(e) => e.target.select()}
        />
      </label>
      <div>
        <Button onClick={() => void copy()}>{t('copy')}</Button>
      </div>
      {manual && <Notice>{t('manual')}</Notice>}
    </div>
  )
}

const limits = { maxUploadGiB: [1, 64], budgetGiB: [1, 128], keepVersions: [0, 1000] }
const fields = Object.keys(limits) as (keyof Settings)[]
export function DriveDialog({
  action: a,
  panel,
  close,
}: {
  action: Action
  panel: Panel
  close: () => void
}) {
  const client = useQueryClient()
  const [name, setName] = useState('')
  const [path, setPath] = useState('')
  const [folder, setFolder] = useState(a.kind === 'enroll' ? a.folder.id : '')
  const [data, setData] = useState(false)
  const [picking, setPicking] = useState(a.kind === 'addFolder')
  const [settings, setSettings] = useState(a.kind === 'editSettings' ? a.settings : panel.settings)
  const [token, setToken] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [unknown, setUnknown] = useState(false)
  const form = useRef<HTMLFormElement>(null)
  const kind = a.kind
  const selected = panel.folders.find((f) => f.id === folder)
  const edit = kind === 'editSettings' || kind === 'enroll' || kind === 'addFolder'
  const dirty =
    !token &&
    (kind === 'editSettings'
      ? fields.some((k) => settings[k] !== a.settings[k])
      : kind === 'addFolder'
        ? !!path
        : kind === 'enroll' && (!!name || folder !== a.folder.id))
  const stale = kind === 'editSettings' && fields.some((k) => panel.settings[k] !== a.settings[k])
  const invalid = kind === 'editSettings' && settings.budgetGiB < settings.maxUploadGiB
  const submit = async () => {
    if (
      busy ||
      unknown ||
      stale ||
      invalid ||
      token ||
      (a.kind === 'editSettings' && !dirty) ||
      !form.current?.reportValidity()
    )
      return
    setBusy(true)
    setError('')
    try {
      switch (a.kind) {
        case 'enroll': {
          if (!selected) return
          const result = await api<{ token: string }>('devices', 'POST', {
            name: name.trim(),
            folder: selected.path,
            folderId: folder,
          })
          setToken(result.token)
          break
        }
        case 'revoke':
          await api('devices', 'DELETE', { id: a.device.id })
          break
        case 'addFolder':
          await api('folders', 'POST', { folder: path })
          break
        case 'removeFolder':
          await api('folders', 'DELETE', { id: a.folder.id })
          break
        case 'editSettings':
          await api('settings', 'POST', { ...settings, previous: a.settings })
          break
        case 'restore':
          await api('restore', 'POST', {
            id: a.folder.id,
            path: a.version.path,
            version: a.version.id,
            revision: a.version.revision ?? '',
          })
          break
      }
      await client.invalidateQueries({ queryKey: panelKey })
      if (kind === 'restore' || kind === 'removeFolder')
        await client.invalidateQueries({ queryKey: ['drive', 'history'] })
      if (kind !== 'enroll') close()
      if (!client.getQueryState(panelKey)?.error) toast(kind + 'Done')
    } catch (e) {
      setError(problem(e, true))
      setUnknown(uncertain(e))
      void client.invalidateQueries({ queryKey: ['drive'] })
    } finally {
      setBusy(false)
    }
  }
  const title = token ? 'token' : picking ? 'choose' : kind
  const help = token ? 'tokenHelp' : kind === 'restore' && !a.version.revision ? 'recoverHelp' : kind + 'Help'
  return (
    <Dialog.Root
      open
      onOpenChange={(open) => {
        if (!open && !busy) close()
      }}
    >
      <Dialog.Portal>
        <Dialog.Overlay className="dialog-overlay" />
        <DialogContent
          className={'settings-dialog drive-dialog' + (picking ? ' folder-picker-dialog' : '')}
          variant={edit ? 'form' : 'compact'}
          intent={token ? 'inspect' : edit ? 'edit' : 'confirm'}
          dirty={dirty && !unknown}
          busy={busy}
          message={t('saving')}
          onCloseAutoFocus={() => {
            queueMicrotask(() => {
              if (document.activeElement === document.body) document.getElementById('drive-refresh')?.focus()
            })
          }}
          header={
            <>
              <Dialog.Title>{t(title)}</Dialog.Title>
              <Dialog.Description>{t(help)}</Dialog.Description>
            </>
          }
          footer={
            <div className="actions">
              {picking ? (
                <Button type="button" onClick={() => setPicking(false)}>
                  {t(path ? 'back' : 'enterPath')}
                </Button>
              ) : null}
              <Button data-dialog-cancel disabled={busy} onClick={close}>
                {t(token || unknown ? 'close' : 'cancel')}
              </Button>
              {!token && !picking && !unknown && (
                <Button
                  type="submit"
                  form="drive-action"
                  className={edit ? 'primary' : 'danger'}
                  disabled={
                    busy ||
                    stale ||
                    invalid ||
                    (kind === 'editSettings' && !dirty) ||
                    (kind === 'enroll' && !selected)
                  }
                >
                  {t(kind === 'editSettings' ? 'save' : kind)}
                </Button>
              )}
            </div>
          }
        >
          {token ? (
            <Token value={token} />
          ) : picking ? (
            <>
              {panel.dataPicker && (
                <label className="field">
                  {t('location')}
                  <select
                    value={data ? 'data' : 'personal'}
                    onChange={(event) => setData(event.target.value === 'data')}
                  >
                    <option value="personal">{t('home')}</option>
                    <option value="data">{t('volumes')}</option>
                  </select>
                </label>
              )}
              <FolderPicker
                key={String(data)}
                policy={data ? 'data' : 'personal'}
                onChoose={(value) => {
                  setPath(value)
                  setPicking(false)
                }}
              />
            </>
          ) : (
            <form
              ref={form}
              id="drive-action"
              className="drive-fields"
              onSubmit={(event) => {
                event.preventDefault()
                void submit()
              }}
            >
              <Target action={a} />
              {kind === 'addFolder' && (
                <>
                  <label className="field">
                    {t('folderPath')}
                    <input value={path} required pattern="/.+" onChange={(e) => setPath(e.target.value)} />
                  </label>
                  <div>
                    <Button type="button" onClick={() => setPicking(true)}>
                      {t('choose')}
                    </Button>
                  </div>
                </>
              )}
              {kind === 'enroll' && (
                <>
                  {location.protocol === 'http:' && !window.isSecureContext && <Notice>{t('plain')}</Notice>}
                  <label className="field">
                    {t('deviceName')}
                    <input
                      value={name}
                      onChange={(e) => {
                        setName(e.target.value)
                        e.target.setCustomValidity(
                          !e.target.value.trim() ||
                            new TextEncoder().encode(e.target.value.trim()).length > 128
                            ? t('nameRule')
                            : '',
                        )
                      }}
                      required
                      maxLength={128}
                      autoComplete="off"
                    />
                  </label>
                  <label className="field">
                    {t('folder')}
                    <select value={folder} required onChange={(e) => setFolder(e.target.value)}>
                      {panel.folders.map((f) => (
                        <option key={f.id} value={f.id}>
                          {f.path}
                        </option>
                      ))}
                    </select>
                  </label>
                  {!selected ? <Notice error>{t('changed')}</Notice> : <span>{selected.path}</span>}
                </>
              )}
              {kind === 'editSettings' && (
                <>
                  {fields.map((k) => (
                    <label key={k} className="field">
                      {t(k)}
                      <input
                        type="number"
                        value={Number.isNaN(settings[k]) ? '' : settings[k]}
                        min={limits[k][0]}
                        max={limits[k][1]}
                        step={1}
                        required
                        onChange={(e) => setSettings({ ...settings, [k]: e.target.valueAsNumber })}
                      />
                    </label>
                  ))}
                  <small>{t('retention')}</small>
                  {stale && <Notice error>{t('changed')}</Notice>}
                  {invalid && <Notice error>{t('budgetRule')}</Notice>}
                </>
              )}
            </form>
          )}
          {error && <Notice error>{error}</Notice>}
        </DialogContent>
      </Dialog.Portal>
    </Dialog.Root>
  )
}
