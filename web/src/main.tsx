import { StrictMode } from "react"
import { createRoot } from "react-dom/client"
import { BrowserRouter } from "react-router"
import { QueryClient } from "@tanstack/react-query"
import { App } from "@/app"
import { applyBrand } from "@/brand"
import { PageBoundary } from "@/components/page-boundary"
import { installClipboardFallback } from "@/lib/clipboard-fallback"
import { retryRead } from "@/lib/retry"
import { Providers } from "@/providers"
import "./styles/globals.css"

const client = new QueryClient({
  defaultOptions: {
    queries: {
      retry: retryRead,
      refetchOnWindowFocus: false,
    },
  },
})

applyBrand()
installClipboardFallback()

createRoot(document.getElementById("root")!).render(
  <StrictMode>
    <BrowserRouter>
      <Providers client={client}>
        <PageBoundary>
          <App />
        </PageBoundary>
      </Providers>
    </BrowserRouter>
  </StrictMode>,
)
