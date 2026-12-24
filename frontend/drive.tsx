import { useState } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { Link } from 'react-router-dom'
import {
  mdiRefresh,
  mdiOpenInNew,
  mdiViewDashboardOutline,
  mdiFolderOutline,
  mdiDevices,
  mdiHistory,
  mdiClipboardTextClockOutline,
  mdiCogOutline,
  mdiFolderSyncOutline,
  mdiFolderPlusOutline,
  mdiShieldKeyOutline,
  mdiCheckCircleOutline,
  mdiAlertOutline,
} from '@mdi/js'
import { Button, Icon, Notice, SectionNav } from '@panasms/ui'
import { registerModule } from '@panasms/runtime'
import { useRouteTab } from '@panasms/navigation'
import { APIError } from '@panasms/client'
import { DriveDialog } from './actions'
import { Versions } from './history'
import {
  api,
  count,
  date,
  panelKey,
  problem,
  sections,
  t,
  title,
  type Action,
  type Panel,
  type Event,
} from './model'
import './drive.css'

const icons = [
  mdiViewDashboardOutline,
  mdiFolderOutline,
  mdiDevices,
  mdiHistory,
  mdiClipboardTextClockOutline,
  mdiCogOutline,
]
const linkToVersions = (id: string) => '/drive/versions?folder=' + encodeURIComponent(id)

function Events({ events }: { events: Event[] }) {
  if (!events.length) return <p className="muted">{t('noEvents')}</p>
  return (
    <ul className="drive-list">
      {events.map((event, index) => {
        const ok = event.status >= 200 && event.status < 300
        return (
          <li key={index}>
            <div>
              <strong>{t('op.' + event.op)}</strong>
              <span>{[event.device, event.folder, event.path].filter(Boolean).join(' · ')}</span>
              <span>{date(event.at)}</span>
            </div>
            <span className={'drive-state ' + (ok ? '' : 'drive-alert')}>
              <Icon path={ok ? mdiCheckCircleOutline : mdiAlertOutline} size={18} />
              {ok ? t('success') : event.status === 409 ? t('conflict') : t('failed', { code: event.status })}
            </span>
          </li>
        )
      })}
    </ul>
  )
}

function Content({
  part,
  panel: p,
  disabled,
  open,
}: {
  part: string
  panel: Panel
  disabled: boolean
  open: (a: Action) => void
}) {
  const add = (
    <Button className="primary" disabled={disabled} onClick={() => open({ kind: 'addFolder' })}>
      <Icon path={mdiFolderPlusOutline} />
      {t('addFolder')}
    </Button>
  )
  const enroll = (folder = p.folders[0]) => (
    <Button className="primary" disabled={disabled} onClick={() => open({ kind: 'enroll', folder })}>
      <Icon path={mdiShieldKeyOutline} />
      {t('enroll')}
    </Button>
  )
  const [conflicts, setConflicts] = useState(false)
  const { stats } = p
  const metrics = [
    ['folders', count(p.folders.length)],
    ['devices', count(p.devices.length)],
    ['completed', count(stats.completed)],
    ['conflicts', count(stats.conflicts)],
    ['failures', count(stats.failed)],
    ['lastSync', date(stats.lastSync)],
  ]
  switch (part) {
    case 'overview':
      return (
        <>
          <div className="drive-intro">
            <div>
              {!disabled && (
                <span className="drive-state">
                  <Icon path={mdiCheckCircleOutline} />
                  {t('ready')}
                </span>
              )}
              <p>
                {t(!p.folders.length ? 'firstFolder' : !p.devices.length ? 'firstDevice' : 'overviewHelp')}
              </p>
            </div>
            {!p.folders.length ? add : enroll()}
          </div>
          <dl className="drive-metrics">
            {metrics.slice(0, p.journalUnavailable ? 2 : undefined).map(([key, value]) => (
              <div key={key}>
                <dt>{t(key)}</dt>
                <dd>{value}</dd>
              </div>
            ))}
          </dl>
          <div className="drive-row">
            <h3>{t('recent')}</h3>
            <Link to="/drive/activity">{t('activity')}</Link>
          </div>
          {p.journalUnavailable ? (
            <Notice error>{t('logError')}</Notice>
          ) : (
            <Events events={p.events.slice(0, 5)} />
          )}
        </>
      )
    case 'folders':
      return (
        <>
          <div className="drive-row">
            <p>{t(p.folders.length ? 'foldersHelp' : 'firstFolder')}</p>
            {add}
          </div>
          <ul className="drive-list">
            {p.folders.map((folder) => {
              const n = p.devices.filter((d) => d.folderId === folder.id).length
              return (
                <li key={folder.id}>
                  <div>
                    <strong>{folder.path}</strong>
                    <span>{t('grants', { n })}</span>
                    {n > 0 && <Link to="/drive/devices">{t('reviewGrants')}</Link>}
                  </div>
                  <div className="drive-actions">
                    {enroll(folder)}
                    <Link to={linkToVersions(folder.id)}>{t('versions')}</Link>
                    {n === 0 && (
                      <Button disabled={disabled} onClick={() => open({ kind: 'removeFolder', folder })}>
                        {t('removeFolder')}
                      </Button>
                    )}
                  </div>
                </li>
              )
            })}
          </ul>
        </>
      )
    case 'devices':
      return (
        <>
          <div className="drive-row">
            <p>{t(!p.folders.length ? 'firstFolder' : p.devices.length ? 'devicesHelp' : 'firstDevice')}</p>
            {p.folders.length ? enroll() : add}
          </div>
          <label className="field">
            {t('endpoint')}
            <input
              readOnly
              value={location.origin + '/api/v1/drive/sync'}
              onFocus={(e) => e.target.select()}
            />
          </label>
          <ul className="drive-list">
            {p.devices.map((device) => (
              <li key={device.id}>
                <div>
                  <strong>{device.name}</strong>
                  <span>{device.folder}</span>
                  <span>
                    {date(device.created)} · {device.id.slice(0, 8)}
                  </span>
                  {device.expired && <span className="drive-alert">{t('expired')}</span>}
                </div>
                <Button disabled={disabled} onClick={() => open({ kind: 'revoke', device })}>
                  {t('revoke')}
                </Button>
              </li>
            ))}
          </ul>
        </>
      )
    case 'versions':
      return p.folders.length ? (
        <Versions panel={p} open={open} disabled={disabled} />
      ) : (
        <>
          <p>{t('firstFolder')}</p>
          {add}
        </>
      )
    case 'activity':
      return p.journalUnavailable ? (
        <Notice error>{t('logError')}</Notice>
      ) : (
        <>
          <p>{t('logHelp')}</p>
          <label className="drive-check">
            <input type="checkbox" checked={conflicts} onChange={(e) => setConflicts(e.target.checked)} />
            {t('onlyConflicts')}
          </label>
          {conflicts && !p.events.some((e) => e.status === 409) ? (
            <p>{t('noConflicts')}</p>
          ) : (
            <Events events={conflicts ? p.events.filter((e) => e.status === 409) : p.events} />
          )}
        </>
      )
    case 'settings':
      return (
        <>
          <p>{t('editSettingsHelp')}</p>
          <dl className="drive-options">
            {(Object.keys(p.settings) as (keyof Panel['settings'])[]).map((k) => (
              <div key={k}>
                <dt>{t(k)}</dt>
                <dd>{k === 'keepVersions' && !p.settings[k] ? t('all') : count(p.settings[k])}</dd>
              </div>
            ))}
          </dl>
          <p>{t('retention')}</p>
          <Button disabled={disabled} onClick={() => open({ kind: 'editSettings', settings: p.settings })}>
            {t('editSettings')}
          </Button>
        </>
      )
  }
}

function Page() {
  const [part] = useRouteTab('/drive', sections, 'overview')
  const [action, open] = useState<Action | null>(null)
  const client = useQueryClient()
  const query = useQuery({
    queryKey: panelKey,
    queryFn: () => api<Panel>('panel'),
    retry: false,
    gcTime: 0,
    refetchOnWindowFocus: !action,
    refetchInterval: action ? false : 30000,
  })
  const denied = query.error instanceof APIError && [401, 403].includes(query.error.status)
  const panel = denied ? undefined : query.data
  return (
    <div className="drive-page">
      <div className="page-heading">
        <h1>{title}</h1>
        <Button
          id="drive-refresh"
          disabled={query.isFetching}
          onClick={() => void client.invalidateQueries({ queryKey: ['drive'] })}
        >
          <Icon path={mdiRefresh} />
          {t(query.isFetching ? 'loading' : 'refresh')}
        </Button>
      </div>
      <div className="section-layout settings-page">
        <SectionNav
          label={title}
          tabs={false}
          value={part}
          items={sections.map((id, i) => ({ id, title: t(id), icon: icons[i], to: '/drive/' + id }))}
        />
        <div className="section-content">
          <section className="drive-panel" aria-labelledby="drive-heading">
            <div className="drive-row drive-heading">
              <h2 id="drive-heading">{t(part)}</h2>
              {!denied && (part === 'overview' || part === 'devices') && (
                <a
                  className="drive-download"
                  href="https://github.com/PaNasMs/drive-client/releases"
                  target="_blank"
                  rel="noopener noreferrer"
                >
                  {t('downloadClient')}
                  <Icon path={mdiOpenInNew} size={18} />
                </a>
              )}
            </div>
            {query.isPending && <Notice>{t('loading')}</Notice>}
            {query.error && (
              <Notice error>
                {panel && <p>{t('stale', { at: date(query.dataUpdatedAt / 1000) })}</p>}
                <p>{problem(query.error)}</p>
                <Button disabled={query.isFetching} onClick={() => void query.refetch()}>
                  {t('retry')}
                </Button>{' '}
                {denied && <Link to="/">{t('desktop')}</Link>}
              </Notice>
            )}
            {panel && <Content key={part} part={part} panel={panel} disabled={!!query.error} open={open} />}
          </section>
        </div>
      </div>
      {action && panel && <DriveDialog action={action} panel={panel} close={() => open(null)} />}
    </div>
  )
}
registerModule({
  id: 'drive',
  title,
  path: '/drive',
  routes: sections,
  icon: mdiFolderSyncOutline,
  memberAccess: true,
  component: Page,
})
