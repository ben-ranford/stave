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

Both callback signatures now accept an explicit context as their first argument.
The existing metadata types retain their fields for revision, session identity,
capabilities, theme and viewport as applicable.

Old reducer and view callbacks:

```go
Reduce: func(meta stave.ReduceContext, model Model, ev event.Event) (Model, []effect.Request, error) {
    return reduce(meta.Context, model, ev)
},
View: func(meta stave.ViewContext, model Model) (semantic.Tree, error) {
    return view(meta.Context, meta.Revision, model)
},
```

New callbacks:

```go
Reduce: func(ctx context.Context, meta stave.ReduceContext, model Model, ev event.Event) (Model, []effect.Request, error) {
    return reduce(ctx, model, ev)
},
View: func(ctx context.Context, meta stave.ViewContext, model Model) (semantic.Tree, error) {
    return view(ctx, meta.Revision, model)
},
```

Use the separate context wherever you previously called `meta.Context` or
`meta.Deadline()`, `meta.Done()`, `meta.Err()`, or `meta.Value(key)`.
For direct invocations, replace `program.View(stave.ViewContext{}, model)`
with `program.View(ctx, stave.ViewContext{}, model)`, and apply the same
first-argument change to reducer calls. Context-free callbacks can declare
the first argument as `_ context.Context`.

The framework owns each callback context's lifetime, and cancels it after the
callback returns. It preserves the caller's values, deadline and cancellation.
