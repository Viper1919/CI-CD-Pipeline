import { useRoute } from './hooks.js'
import RunList from './RunList.jsx'
import RunDetail from './RunDetail.jsx'

export default function App() {
  const route = useRoute()
  return (
    <div className="app">
      <header className="topbar">
        <a href="#/" className="brand">CI/CD Pipeline</a>
      </header>
      <main>
        {route.page === 'run' ? <RunDetail id={route.id} /> : <RunList />}
      </main>
    </div>
  )
}
