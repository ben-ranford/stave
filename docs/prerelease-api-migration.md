# Prerelease API migration after v1.0.0-rc.2

The next release candidate moves cancellation to the render call and groups
drawing metadata in one typed option value. The render output, semantic
identifiers, wire contracts and published snapshot schemas are unchanged.

## Rendering

Old call with a caller-owned context:

```go
result, err := render.Render(render.Request{
    Context: ctx,
    Tree: tree,
    Theme: resolved,
    Capabilities: caps,
})
```

New call:

```go
result, err := render.RenderContext(ctx, render.Request{
    Tree: tree,
    Theme: resolved,
    Capabilities: caps,
})
```

For selected products, replace `render.RenderSelected(req, outputs)` when
`req.Context` was populated with `render.RenderSelectedContext(ctx, req, outputs)`.
Requests no longer have a Context field. Context-free calls to
`render.Render(req)` and `render.RenderSelected(req, outputs)` still work.
A nil context passed to the context-aware entry points retains the previous
background-context behavior.

## Surface drawing

Old call:

```go
updated, err := grid.WithText(x, y, text, style, link, nodeID, generation, clip)
```

New call:

```go
updated, err := grid.WithText(x, y, text, surface.TextOptions{
    Style: style,
    Link: link,
    NodeID: nodeID,
    Generation: generation,
    Clip: clip,
})
```

Apply the same argument grouping to `Surface.WithStyledGrapheme` and
`Builder.WithText`. The zero values for individual drawing options keep
their existing meanings. The immutable Surface and mutable Builder retain
their respective return values.

## Reducer and view contexts

The callback signatures and named `Context` fields are source-compatible.
`ReduceContext` and `ViewContext` now embed `context.Context`, promoting
the four existing context methods. Continue passing them directly to
context-aware APIs during the callback. The framework owns their lifetime;
they are cancelled when the reducer or view returns. Reflection users will
observe an embedded field in place of the former named field.
