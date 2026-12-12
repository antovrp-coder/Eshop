-- Seed initial StyleHome warehouse, categories, products, variants, stock, and coupons.
-- Safe to run repeatedly (idempotent via ON CONFLICT DO NOTHING).

INSERT INTO inventory_schema.warehouses (id, code, name, country_code, city, is_active)
VALUES ('10000000-0000-0000-0000-000000000001', 'wh-main-us-east', 'US East Main Warehouse', 'US', 'Newark', TRUE)
ON CONFLICT (code) DO NOTHING;

INSERT INTO catalog_schema.categories (id, name, slug, description, image_url) VALUES
    ('20000000-0000-0000-0000-000000000001', 'Living Room', 'living-room', 'Architectural seating, sofas, and coffee tables.', 'https://images.unsplash.com/photo-1555041469-a586c61ea9bc?auto=format&fit=crop&w=800&q=80'),
    ('20000000-0000-0000-0000-000000000002', 'Modern Lighting', 'lighting', 'Pendant lights, Scandinavian floor lamps, and sconces.', 'https://images.unsplash.com/photo-1507473885765-e6ed057f782c?auto=format&fit=crop&w=800&q=80'),
    ('20000000-0000-0000-0000-000000000003', 'Study & Office', 'workspace', 'Ergonomic oak desks, chairs, and acoustic storage.', 'https://images.unsplash.com/photo-1518455027359-f3f8164ba6bd?auto=format&fit=crop&w=800&q=80'),
    ('20000000-0000-0000-0000-000000000004', 'Art & Ceramics', 'art-decor', 'Handmade vases, stoneware accents, and tactile textiles.', 'https://images.unsplash.com/photo-1612196808214-b8e1d6145a8c?auto=format&fit=crop&w=800&q=80')
ON CONFLICT (slug) DO NOTHING;

INSERT INTO catalog_schema.products (id, category_id, title, slug, description, brand, base_price_cents, currency, is_featured, average_rating, review_count, tags) VALUES
    ('30000000-0000-0000-0000-000000000001', '20000000-0000-0000-0000-000000000001', 'Aethelgard Velvet Sectional Sofa', 'aethelgard-velvet-sectional-sofa', 'Deep-seated modular sofa tailored in Italian velvet with solid FSC-certified walnut legs and feather-down wrap cushions.', 'StyleHome Atelier', 249900, 'USD', TRUE, 4.90, 84, ARRAY['sofa','velvet','living','luxury']),
    ('30000000-0000-0000-0000-000000000002', '20000000-0000-0000-0000-000000000001', 'Lumen Minimalist Oak Dining Table', 'lumen-minimalist-oak-dining-table', 'Crafted from single-origin white oak with soft chamfered edges and concealed structural steel braces.', 'Nordic Forms', 125000, 'USD', TRUE, 4.80, 52, ARRAY['table','oak','minimalist','dining']),
    ('30000000-0000-0000-0000-000000000003', '20000000-0000-0000-0000-000000000002', 'Nordic Brass & Opal Arc Floor Lamp', 'nordic-brass-opal-arc-floor-lamp', 'Hand-spun brushed brass arc with a handblown frosted opal glass globe and solid travertine pedestal base.', 'Lumiere Studio', 42000, 'USD', TRUE, 4.95, 118, ARRAY['lighting','lamp','brass','scandinavian']),
    ('30000000-0000-0000-0000-000000000004', '20000000-0000-0000-0000-000000000004', 'Wabi-Sabi Stoneware Ceramic Vessel Set', 'wabi-sabi-stoneware-ceramic-vessel-set', 'Trio of sculptural terracotta and grogged stoneware vessels finished in reactive matte glaze.', 'Terra Arte', 18500, 'USD', TRUE, 4.70, 39, ARRAY['ceramics','decor','vase','handmade']),
    ('30000000-0000-0000-0000-000000000005', '20000000-0000-0000-0000-000000000003', 'Kanso Solid Walnut Ergonomic Desk', 'kanso-solid-walnut-ergonomic-desk', 'Dual-motor motorized sit-to-stand desk with a 1.75 inch thick solid American walnut desktop and integrated wire management tray.', 'StyleHome Atelier', 98000, 'USD', TRUE, 4.90, 65, ARRAY['desk','workspace','walnut','ergonomic'])
ON CONFLICT (slug) DO NOTHING;

INSERT INTO catalog_schema.product_variants (id, product_id, sku, title, price_cents, compare_at_price_cents) VALUES
    ('40000000-0000-0000-0000-000000000001', '30000000-0000-0000-0000-000000000001', 'VELVET-SOFA-BLU', 'Midnight Navy / Right Sectional', 249900, 289900),
    ('40000000-0000-0000-0000-000000000002', '30000000-0000-0000-0000-000000000001', 'VELVET-SOFA-GRN', 'Forest Emerald / Left Sectional', 259900, NULL),
    ('40000000-0000-0000-0000-000000000003', '30000000-0000-0000-0000-000000000002', 'LUMEN-OAK-01', '72 inch / Natural Oak', 125000, NULL),
    ('40000000-0000-0000-0000-000000000004', '30000000-0000-0000-0000-000000000003', 'NORDIC-FLOOR-LAMP', 'Brushed Brass / Opal', 42000, 49000),
    ('40000000-0000-0000-0000-000000000005', '30000000-0000-0000-0000-000000000004', 'CERAMIC-VASE-SET', 'Set of 3 / Sand Dune', 18500, NULL),
    ('40000000-0000-0000-0000-000000000006', '30000000-0000-0000-0000-000000000005', 'MINIMAL-DESK-WHT', '60x30 in / Walnut + White Frame', 98000, NULL)
ON CONFLICT (sku) DO NOTHING;

INSERT INTO catalog_schema.variant_attributes (id, variant_id, name, value) VALUES
    ('50000000-0000-0000-0000-000000000001', '40000000-0000-0000-0000-000000000001', 'Color', 'Midnight Navy'),
    ('50000000-0000-0000-0000-000000000002', '40000000-0000-0000-0000-000000000001', 'Configuration', 'Right-Facing'),
    ('50000000-0000-0000-0000-000000000003', '40000000-0000-0000-0000-000000000002', 'Color', 'Forest Emerald'),
    ('50000000-0000-0000-0000-000000000004', '40000000-0000-0000-0000-000000000002', 'Configuration', 'Left-Facing'),
    ('50000000-0000-0000-0000-000000000005', '40000000-0000-0000-0000-000000000003', 'Size', '72 inch (Seats 6)'),
    ('50000000-0000-0000-0000-000000000006', '40000000-0000-0000-0000-000000000003', 'Finish', 'Natural Matte'),
    ('50000000-0000-0000-0000-000000000007', '40000000-0000-0000-0000-000000000004', 'Finish', 'Brushed Brass'),
    ('50000000-0000-0000-0000-000000000008', '40000000-0000-0000-0000-000000000005', 'Color', 'Sand Dune'),
    ('50000000-0000-0000-0000-000000000009', '40000000-0000-0000-0000-000000000006', 'Size', '60 x 30 inches'),
    ('50000000-0000-0000-0000-000000000010', '40000000-0000-0000-0000-000000000006', 'Frame Color', 'Matte White')
ON CONFLICT (id) DO NOTHING;

INSERT INTO catalog_schema.product_images (id, product_id, variant_id, url, is_featured, sort_order) VALUES
    ('60000000-0000-0000-0000-000000000001', '30000000-0000-0000-0000-000000000001', '40000000-0000-0000-0000-000000000001', 'https://images.unsplash.com/photo-1555041469-a586c61ea9bc?auto=format&fit=crop&w=1000&q=80', TRUE, 0),
    ('60000000-0000-0000-0000-000000000002', '30000000-0000-0000-0000-000000000001', '40000000-0000-0000-0000-000000000002', 'https://images.unsplash.com/photo-1493663284031-b7e3aefcae8e?auto=format&fit=crop&w=1000&q=80', FALSE, 1),
    ('60000000-0000-0000-0000-000000000003', '30000000-0000-0000-0000-000000000002', '40000000-0000-0000-0000-000000000003', 'https://images.unsplash.com/photo-1577140917170-285929fb55b7?auto=format&fit=crop&w=1000&q=80', TRUE, 0),
    ('60000000-0000-0000-0000-000000000004', '30000000-0000-0000-0000-000000000003', '40000000-0000-0000-0000-000000000004', 'https://images.unsplash.com/photo-1507473885765-e6ed057f782c?auto=format&fit=crop&w=1000&q=80', TRUE, 0),
    ('60000000-0000-0000-0000-000000000005', '30000000-0000-0000-0000-000000000004', '40000000-0000-0000-0000-000000000005', 'https://images.unsplash.com/photo-1612196808214-b8e1d6145a8c?auto=format&fit=crop&w=1000&q=80', TRUE, 0),
    ('60000000-0000-0000-0000-000000000006', '30000000-0000-0000-0000-000000000005', '40000000-0000-0000-0000-000000000006', 'https://images.unsplash.com/photo-1518455027359-f3f8164ba6bd?auto=format&fit=crop&w=1000&q=80', TRUE, 0)
ON CONFLICT (id) DO NOTHING;

INSERT INTO inventory_schema.stock_levels (sku, warehouse_id, quantity, reserved, allow_backorder) VALUES
    ('LUMEN-OAK-01', '10000000-0000-0000-0000-000000000001', 50, 0, FALSE),
    ('VELVET-SOFA-BLU', '10000000-0000-0000-0000-000000000001', 15, 0, FALSE),
    ('VELVET-SOFA-GRN', '10000000-0000-0000-0000-000000000001', 12, 0, FALSE),
    ('MINIMAL-DESK-WHT', '10000000-0000-0000-0000-000000000001', 30, 0, FALSE),
    ('CERAMIC-VASE-SET', '10000000-0000-0000-0000-000000000001', 100, 0, FALSE),
    ('NORDIC-FLOOR-LAMP', '10000000-0000-0000-0000-000000000001', 45, 0, FALSE),
    ('ARTISAN-RUG-8X10', '10000000-0000-0000-0000-000000000001', 20, 0, FALSE)
ON CONFLICT (sku, warehouse_id) DO NOTHING;

INSERT INTO promotion_schema.coupons (code, description, discount_type, discount_value, min_order_cents, starts_at, expires_at, is_active) VALUES
    ('WELCOME10', '10% off welcome discount', 'PERCENTAGE', 10, 0, NOW() - INTERVAL '1 day', NOW() + INTERVAL '5 years', TRUE),
    ('STYLE50', '$50 off order', 'FIXED', 5000, 0, NOW() - INTERVAL '1 day', NOW() + INTERVAL '5 years', TRUE)
ON CONFLICT (code) DO NOTHING;
