import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createRoot } from "react-dom/client";
import { createBrowserRouter } from "react-router";
import { RouterProvider } from "react-router/dom";
import { ShellLayout, WorkspacePage } from "./ShellLayout";
import { SettingsPage } from "./SettingsPage";
import "./shell.css";

const queryClient = new QueryClient();
const router = createBrowserRouter([
  {
    element: <ShellLayout />,
    children: [
      { index: true, element: <WorkspacePage /> },
      { path: "settings", element: <SettingsPage /> },
      { path: "*", element: <WorkspacePage /> },
    ],
  },
]);

const root = document.getElementById("root");
if (!root) throw new Error("缺少工作台页面的挂载节点");
createRoot(root).render(
  <QueryClientProvider client={queryClient}>
    <RouterProvider router={router} />
  </QueryClientProvider>,
);
