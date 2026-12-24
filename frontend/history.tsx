import { useState } from 'react'
import { useInfiniteQuery } from '@tanstack/react-query'
import { useSearchParams } from 'react-router-dom'
import { Button, Notice, bytes } from '@panasms/ui'
import { api, problem, t, date, type History, type Panel, type Action } from './model'

export function Versions({
  panel,
  open,
  disabled,
}: {
  panel: Panel
  open: (action: Action) => void
  disabled: boolean
}) {
  const [params, setParams] = useSearchParams()
  const folder = panel.folders.find((f) => f.id === params.get('folder'))
  const [text, setText] = useState('')
  const [path, setPath] = useState('')
  const query = useInfiniteQuery({
    queryKey: ['drive', 'history', folder?.id, path],
    enabled: !!folder && !disabled,
    initialPageParam: 0,
    queryFn: ({ pageParam }) => api<History>('history', 'POST', { id: folder!.id, path, offset: pageParam }),
    getNextPageParam: (last) => (last.more ? last.offset : undefined),
    retry: false,
    refetchOnWindowFocus: false,
    staleTime: 0,
    gcTime: 0,
  })
  const pages = query.data?.pages
  const records = pages?.flatMap((p) => p.history ?? [])
  const missing = params.has('folder') && !folder
  return (
    <>
      <p>{t('versionsHelp')}</p>
      <label className="field">
        {t('folder')}
        <select
          value={folder?.id ?? ''}
          onChange={(e) => {
            setText('')
            setPath('')
            setParams(e.target.value ? { folder: e.target.value } : {})
          }}
        >
          <option value="">{t('choose')}</option>
          {panel.folders.map((f) => (
            <option key={f.id} value={f.id}>
              {f.path}
            </option>
          ))}
        </select>
      </label>
      {missing && <Notice error>{t('missing')}</Notice>}
      {folder && (
        <>
          <p>
            <strong>{folder.path}</strong>
          </p>
          <form
            className="drive-filter"
            onSubmit={(e) => {
              e.preventDefault()
              setPath(text)
            }}
          >
            <label className="field">
              {t('relative')}
              <input
                type="search"
                value={text}
                onChange={(e) => setText(e.target.value)}
                placeholder="Documents/report.pdf"
              />
            </label>
            <Button type="submit">{t('find')}</Button>
            {(text || path) && (
              <Button
                type="button"
                onClick={() => {
                  setPath('')
                  setText('')
                }}
              >
                {t('reset')}
              </Button>
            )}
          </form>
          {path && <p>{t('filter', { path })}</p>}
          {query.isFetching && <Notice>{t('loading')}</Notice>}
          {query.error && (
            <Notice error>
              {problem(query.error)} <Button onClick={() => void query.refetch()}>{t('retry')}</Button>
            </Notice>
          )}
          {pages && (
            <p>
              {t('usage', { size: bytes(pages[0].used), limit: bytes(panel.settings.budgetGiB * 2 ** 30) })}
            </p>
          )}
          {pages?.some((p) => p.legacy) && <Notice>{t('legacy')}</Notice>}
          {records && records.length === 0 && !query.hasNextPage && !query.error && (
            <p>{t(path ? 'noResults' : 'noVersions')}</p>
          )}
          <ul className="drive-list">
            {records?.map((v) => (
              <li key={v.id}>
                <div>
                  <strong>{v.path}</strong>
                  <span>
                    {date(v.saved / 1e9)} · {bytes(v.size)}
                  </span>
                  {v.unavailable ? (
                    <span>{t('unavailable')}</span>
                  ) : (
                    <span>{t(v.revision ? 'replace' : 'recover')}</span>
                  )}
                </div>
                {!v.unavailable && (
                  <Button
                    disabled={disabled || !!query.error || query.isFetching}
                    onClick={() => open({ kind: 'restore', folder, version: v })}
                  >
                    {t('restore')}
                  </Button>
                )}
              </li>
            ))}
          </ul>
          {query.hasNextPage && (
            <Button disabled={query.isFetching} onClick={() => void query.fetchNextPage()}>
              {t('more')}
            </Button>
          )}
        </>
      )}
    </>
  )
}
