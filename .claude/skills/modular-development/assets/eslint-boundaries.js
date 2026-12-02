// 供采用 src/{app,modules,shared} 布局的项目使用。从项目根目录运行 ESLint。
// 检查静态 import 和 re-export，支持相对路径、src/ 路径和映射到 src 的 @/ 别名。
// 自定义别名、动态导入和 require 由项目补充。TypeScript 和 Vue 沿用项目现有解析器。
// 在 eslint.config.js 中用 export default [...otherConfigs, ...layerBoundaries] 接入。

import { relative, sep, posix } from 'node:path'

const modulePath = /^src\/modules\/([^/]+)(?:\/(.*))?$/
const publicEntry = /^(?:index(?:\.[cm]?[jt]sx?)?)?$/
const sourceLayer = /\.(controller|service|rules|repository)\.[cm]?[jt]sx?$/
const restrictedLayers = {
  controller: /\.(repository|api|rules)(?:\.[cm]?[jt]sx?)?$/,
  service: /\.controller(?:\.[cm]?[jt]sx?)?$/,
  rules: /\.(controller|service|repository|api)(?:\.[cm]?[jt]sx?)?$/,
  repository: /\.(controller|service|rules)(?:\.[cm]?[jt]sx?)?$/,
}

const boundaries = {
  meta: {
    schema: [],
    messages: {
      privateModule: '通过对方模块的公开入口导入',
      sharedDependency: '公共层不能导入业务模块或应用入口',
      layerDependency: '导入违反本项目的分层依赖方向',
    },
  },
  create(context) {
    const filename = relative(context.cwd, context.filename).split(sep).join('/')
    const sourceModule = filename.match(modulePath)?.[1]
    const layer = filename.match(sourceLayer)?.[1]
    const inShared = filename.startsWith('src/shared/')

    function checkImport(node) {
      const specifier = node.source?.value
      if (typeof specifier !== 'string') return

      let target
      if (specifier.startsWith('./') || specifier.startsWith('../') || specifier === '.' || specifier === '..') {
        target = posix.join(posix.dirname(filename), specifier)
      } else if (specifier.startsWith('@/')) {
        target = posix.join('src', specifier.slice(2))
      } else if (specifier.startsWith('src/')) {
        target = posix.normalize(specifier)
      } else {
        return
      }

      const importedModule = target.match(modulePath)
      if (inShared && (importedModule || target === 'src/app' || target.startsWith('src/app/'))) {
        context.report({ node: node.source, messageId: 'sharedDependency' })
        return
      }
      if (importedModule && importedModule[1] !== sourceModule && !publicEntry.test(importedModule[2] ?? '')) {
        context.report({ node: node.source, messageId: 'privateModule' })
        return
      }
      if (!layer) return

      const infrastructure = target.startsWith('src/shared/infrastructure/')
      const database = /^src\/shared\/infrastructure\/(db|database)(?:[./]|$)/.test(target)
      if (restrictedLayers[layer]?.test(target) || (layer === 'rules' && infrastructure) || (layer === 'controller' && database)) {
        context.report({ node: node.source, messageId: 'layerDependency' })
      }
    }

    return {
      ImportDeclaration: checkImport,
      ExportNamedDeclaration: checkImport,
      ExportAllDeclaration: checkImport,
    }
  },
}

export const layerBoundaries = [
  {
    files: ['src/{app,modules,shared}/**/*.{js,mjs,cjs,jsx,ts,mts,cts,tsx,vue}'],
    plugins: { 'module-boundaries': { rules: { imports: boundaries } } },
    rules: { 'module-boundaries/imports': 'error' },
  },
]
