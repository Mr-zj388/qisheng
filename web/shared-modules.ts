// 键为浏览器可解析的模块名，值用于构建产物命名。
export const sharedModules = {
  react: "react",
  "react/jsx-runtime": "react-jsx",
  "react-dom": "react-dom",
  "react-dom/client": "react-dom-client",
  "react-router": "react-router",
  "react-router/dom": "react-router-dom",
  "@tanstack/react-query": "react-query",
  antd: "antd",
  "@ant-design/icons": "ant-design-icons",
  "@bufbuild/protobuf": "protobuf",
  "@bufbuild/protobuf/codegenv2": "protobuf-codegen",
  "@bufbuild/protobuf/wkt": "protobuf-wkt",
  "@qisheng/ui-sdk": "ui-sdk",
} as const;
