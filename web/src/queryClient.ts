import { QueryCache, QueryClient } from "@tanstack/react-query";
import { ApiError } from "./api";

export const queryClient: QueryClient = new QueryClient({
  // A 423 means the journal locked behind the page's back: look at the vault now.
  queryCache: new QueryCache({
    onError: (error) => {
      if (error instanceof ApiError && error.status === 423) void queryClient.invalidateQueries({ queryKey: ["vault"] });
    },
  }),
  defaultOptions: { queries: { retry: false, refetchOnWindowFocus: true } },
});
