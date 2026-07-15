// Thin fetch wrappers over the read API. Relative URLs work in both worlds:
// the Vite dev proxy in development, same-origin STATIC_DIR serving in prod.

async function getJSON(url) {
  const res = await fetch(url)
  if (!res.ok) {
    throw new Error(`${res.status} ${res.statusText}`)
  }
  return res.json()
}

export const listRuns = () => getJSON('/api/runs')
export const getRun = (id) => getJSON(`/api/runs/${id}`)
