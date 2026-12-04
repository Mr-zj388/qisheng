import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createRoot } from "react-dom/client";
import { createBrowserRouter } from "react-router";
import { RouterProvider } from "react-router/dom";
import { ShellLayout, WorkspacePage } from "./ShellLayout";
import { SettingsPage } from "./SettingsPage";
import { exchangeLoginToken } from "./login.api";
import { createPluginWeb } from "./plugin-web";
import "./shell.css";

async function startShell() {
  const fragment = new URLSearchParams(window.location.hash.slice(1));
  const token = fragment.get("login");
  let loginFailed = false;
  if (token !== null) {
    try {
      await exchangeLoginToken(token);
    } catch {
      loginFailed = true;
    } finally {
      window.history.replaceState(
        window.history.state,
        "",
        window.location.pathname + window.location.search,
      );
    }
  }

  const queryClient = new QueryClient();
  const { homeRoute, navigation, settings, patchRoutesOnNavigation } =
    createPluginWeb();
  const router = createBrowserRouter(
    [
      {
        id: "shell",
        element: (
          <ShellLayout loginFailed={loginFailed} navigation={navigation} />
        ),
        children: [
          { index: true, element: <WorkspacePage homeRoute={homeRoute} /> },
          { path: "settings", element: <SettingsPage sections={settings} /> },
          { path: "*", element: <WorkspacePage /> },
        ],
      },
    ],
    { patchRoutesOnNavigation },
  );
  const root = document.getElementById("root");
  if (!root) throw new Error("缺少工作台页面的挂载节点");
  createRoot(root).render(
    <QueryClientProvider client={queryClient}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );
}

void startShell();
