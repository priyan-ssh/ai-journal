import { QueryCache, QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import { ApiError } from "./api";
import App from "./App";
import "./index.css";

const queryClient: QueryClient = new QueryClient({
  // A 423 means the journal locked behind the page's back: look at the vault now.
  queryCache: new QueryCache({
    onError: (error) => {
      if (error instanceof ApiError && error.status === 423) void queryClient.invalidateQueries({ queryKey: ["vault"] });
    },
  }),
  defaultOptions: { queries: { retry: false, refetchOnWindowFocus: true } },
});

const root = document.getElementById("root");
if (!root) throw new Error("missing #root");

createRoot(root).render(
  <StrictMode>
    <QueryClientProvider client={queryClient}>
      <App />
    </QueryClientProvider>
  </StrictMode>,
);
