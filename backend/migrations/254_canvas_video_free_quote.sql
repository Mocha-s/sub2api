-- Canvas 系列可以显式配置免费生成；price 列保持 NOT NULL，沿用原有精度。
ALTER TABLE canvas_video_quotes
    DROP CONSTRAINT IF EXISTS canvas_video_quotes_price_check,
    ADD CONSTRAINT canvas_video_quotes_price_check CHECK (price >= 0 AND price <> 'NaN'::numeric);
