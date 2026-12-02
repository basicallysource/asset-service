-- Which assets a resource opens. A resource is something another service
-- protects and an identity service grants to browsers (a shared folder, say);
-- a browser that shows a ticket for it may read the assets bound to it here.
-- Whoever may write an asset's namespace binds it; the namespace is kept so a
-- caller replacing a resource's list touches only namespaces it may write.
CREATE TABLE resource_assets (
    resource   TEXT NOT NULL,
    asset_key  TEXT NOT NULL,
    namespace  TEXT NOT NULL,
    created_at TEXT NOT NULL,
    PRIMARY KEY (resource, asset_key)
);

CREATE INDEX resource_assets_key ON resource_assets (asset_key);
